package collect

import (
	"bytes"
	"encoding/json"
	"errors"
	"path/filepath"

	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/destination"
	"yggdrasil/internal/handoff/send"
	"yggdrasil/internal/handoff/sshpeer"
	"yggdrasil/internal/handoff/start"
	"yggdrasil/internal/strictjson"
)

const RemoteConfigContract = "ygg.handoff.collect-ssh-config.v1"
const MaxRemoteConfigBytes = 64 << 10

// RemoteConfig selects the independent collect helper, never the send helper.
// SSH configuration and its hooks remain trusted local dependencies.
type RemoteConfig struct {
	Contract                  string `json:"contract"`
	Version                   int    `json:"version"`
	Machine                   string `json:"machine"`
	SSHPath                   string `json:"ssh_path"`
	SSHDigest                 string `json:"ssh_digest"`
	RemoteCollectHelperPath   string `json:"remote_collect_helper_path"`
	RemoteCollectHelperDigest string `json:"remote_collect_helper_digest"`
	WorkDir                   string `json:"work_dir"`
	HomeDir                   string `json:"home_dir"`
	AuthSocket                string `json:"auth_socket"`
}

func (c RemoteConfig) SSHConfig() sshpeer.CollectConfig {
	return sshpeer.CollectConfig{SSHPath: c.SSHPath, SSHDigest: c.SSHDigest, RemoteCollectHelperPath: c.RemoteCollectHelperPath, RemoteCollectHelperDigest: c.RemoteCollectHelperDigest, WorkDir: c.WorkDir, HomeDir: c.HomeDir, AuthSocket: c.AuthSocket}
}

func remoteOverlap(a, b string) bool { return collectWithin(a, b) || collectWithin(b, a) }

// Validate is offline. Home may be an ancestor of protected roots.
func (c RemoteConfig) Validate(p start.Profile, recoveryRoot string) error {
	if p.Validate() != nil || c.Contract != RemoteConfigContract || c.Version != 1 || !start.ValidMachine(c.Machine) || c.Machine != p.Remote.SSHHost || !collectHash.MatchString(c.SSHDigest) || !collectHash.MatchString(c.RemoteCollectHelperDigest) {
		return ErrRequest
	}
	for _, s := range []string{c.SSHPath, c.RemoteCollectHelperPath, c.WorkDir, recoveryRoot} {
		if !validCollectPath(s) {
			return ErrRequest
		}
	}
	if (c.HomeDir != "/" && !validCollectPath(c.HomeDir)) || (c.AuthSocket != "" && !validCollectPath(c.AuthSocket)) {
		return ErrRequest
	}
	for _, root := range collectRoots(p) {
		if remoteOverlap(root, c.WorkDir) || remoteOverlap(root, recoveryRoot) {
			return ErrRequest
		}
	}
	if remoteOverlap(c.WorkDir, recoveryRoot) {
		return ErrRequest
	}
	for _, root := range append(collectRoots(p), c.WorkDir, recoveryRoot) {
		if handoff.ValidatePaths([]string{root[1:]}) != nil {
			return ErrRequest
		}
	}
	b, err := json.Marshal(c)
	if err != nil || len(b) > MaxRemoteConfigBytes {
		return ErrBounds
	}
	return nil
}

type RemoteInputs struct {
	Profile                start.Profile
	OperationID, CaptureID string
	LocalReady             start.LocalResult
	Policy                 Policy
	WorkspaceReceipt       destination.WorkspaceReceipt
	SendReview             send.Review
	Transport              RemoteConfig
	RecoveryRoot           string
}

func remoteRoots(in RemoteInputs) []string {
	return append(collectRoots(in.Profile), in.RecoveryRoot, in.Transport.WorkDir)
}

func LoadRemoteInputs(profileFile, machine, operationID, captureID, readyFile, policyFile, workspaceReceiptFile, sendReviewFile, transportFile, recoveryRoot string) (RemoteInputs, error) {
	if !start.ValidMachine(machine) || !collectUUID.MatchString(operationID) || !collectUUID.MatchString(captureID) {
		return RemoteInputs{}, ErrRequest
	}
	names := []string{profileFile, readyFile, policyFile, workspaceReceiptFile, sendReviewFile, transportFile, recoveryRoot}
	for i := range names {
		var err error
		names[i], err = collectAbsolute(names[i])
		if err != nil {
			return RemoteInputs{}, err
		}
	}
	before, err := InspectStream(names[0])
	if err != nil {
		return RemoteInputs{}, err
	}
	p, err := start.LoadSelectedProfile(names[0], machine)
	if err != nil {
		return RemoteInputs{}, errors.Join(ErrRequest, safeError(err))
	}
	// This must precede every protected-file acquisition, even config decoding.
	roots := append(collectRoots(p), names[6])
	if err = collectPhysicalRoots(roots); err != nil {
		return RemoteInputs{}, err
	}
	after, err := InspectStream(names[0])
	if err != nil || before != after {
		return RemoteInputs{}, ErrStale
	}
	for _, name := range names[:6] {
		if !collectExternal(name, roots) {
			return RemoteInputs{}, ErrFile
		}
	}
	data, err := readCollectInput(names[5], MaxRemoteConfigBytes, roots)
	if err != nil {
		return RemoteInputs{}, err
	}
	in := RemoteInputs{Profile: p, OperationID: operationID, CaptureID: captureID, RecoveryRoot: names[6]}
	if strictjson.Decode(data, &in.Transport) != nil || !completeEncoding(data, in.Transport) {
		return RemoteInputs{}, ErrRequest
	}
	if err = in.Transport.Validate(p, in.RecoveryRoot); err != nil {
		return RemoteInputs{}, err
	}
	roots = remoteRoots(in)
	if err = collectPhysicalRoots(roots); err != nil {
		return RemoteInputs{}, err
	}
	for _, name := range names[:6] {
		if !collectExternal(name, roots) {
			return RemoteInputs{}, ErrFile
		}
	}
	// Reacquire config under the complete work-directory fence as well.
	again, err := readCollectInput(names[5], MaxRemoteConfigBytes, roots)
	if err != nil {
		return RemoteInputs{}, err
	}
	if !bytes.Equal(data, again) {
		return RemoteInputs{}, ErrStale
	}
	data, err = readCollectInput(names[1], start.MaxPreviewBytes, roots)
	if err != nil {
		return RemoteInputs{}, err
	}
	in.LocalReady, err = start.DecodeLocalReady(bytes.NewReader(data))
	if err != nil {
		return RemoteInputs{}, ErrLocalReady
	}
	data, err = readCollectInput(names[2], MaxPolicyBytes, roots)
	if err != nil {
		return RemoteInputs{}, err
	}
	in.Policy, err = DecodePolicy(data, p)
	if err != nil {
		return RemoteInputs{}, err
	}
	data, err = readCollectInput(names[3], 64<<10, roots)
	if err != nil {
		return RemoteInputs{}, err
	}
	if strictjson.Decode(data, &in.WorkspaceReceipt) != nil || !completeEncoding(data, in.WorkspaceReceipt) {
		return RemoteInputs{}, ErrRequest
	}
	data, err = readCollectInput(names[4], send.MaxReviewBytes, roots)
	if err != nil {
		return RemoteInputs{}, err
	}
	in.SendReview, err = send.DecodeReview(bytes.NewReader(data))
	if err != nil {
		return RemoteInputs{}, ErrStale
	}
	if _, err = PreviewRemote(in); err != nil {
		return RemoteInputs{}, err
	}
	return in, nil
}

// Validate before cloning: caller-owned unbounded trees must not be marshaled.
func currentRemoteInputsSnapshot(in RemoteInputs) (RemoteInputs, error) {
	if _, err := PreviewRemote(in); err != nil {
		return RemoteInputs{}, err
	}
	b, err := json.Marshal(in)
	if err != nil {
		return RemoteInputs{}, ErrRequest
	}
	var out RemoteInputs
	if json.Unmarshal(b, &out) != nil {
		return RemoteInputs{}, ErrRequest
	}
	return out, nil
}

func LoadRemoteReview(filename string, in RemoteInputs) (RemoteReview, error) {
	p, err := PreviewRemote(in)
	if err != nil {
		return RemoteReview{}, err
	}
	name, err := collectAbsolute(filename)
	if err != nil {
		return RemoteReview{}, err
	}
	b, err := readCollectInput(name, MaxRemoteReviewBytes, remoteRoots(in))
	if err != nil {
		return RemoteReview{}, err
	}
	r, err := DecodeRemoteReview(bytes.NewReader(b))
	if err != nil {
		return RemoteReview{}, err
	}
	if r.Preview.Digest != p.Digest {
		return RemoteReview{}, ErrStale
	}
	return r, nil
}

func remoteDirectory(root, id string) string { return filepath.Join(root, "collect-"+id) }
