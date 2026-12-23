//go:build linux && (amd64 || arm64)

package destination

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"reflect"
	"strings"

	"golang.org/x/sys/unix"
	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/transfer"
)

type stageDeps struct {
	probe      func(context.Context, *os.File, rootSignature) (storageSample, error)
	io         stageIO
	checkpoint func(string) error
}
type stageControl struct {
	data  []byte
	state stageState
}
type stageIntent struct {
	Contract                string `json:"contract"`
	OperationID             string `json:"operation_id"`
	WorkspaceID             string `json:"workspace_id"`
	Incarnation             string `json:"incarnation"`
	ManifestDigest          string `json:"manifest_digest"`
	PolicyDigest            string `json:"policy_digest"`
	DestinationPolicyDigest string `json:"destination_policy_digest"`
	StagingPolicyDigest     string `json:"staging_policy_digest"`
}

func stagePlatform(ctx context.Context, a *Admission, m handoff.Export, approval StageApproval, in io.Reader) (StageResult, error) {
	return stage(ctx, a, m, approval, in, stageDeps{probe: probeLinux, io: nativeStageIO()})
}

func stagingApprovalValid(a *Admission, m handoff.Export, approval StageApproval) (string, error) {
	if err := m.Validate(); err != nil {
		if errors.Is(err, handoff.ErrLimitExceeded) {
			return "", errors.Join(ErrLimit, err)
		}
		return "", errors.Join(ErrManifest, err)
	}
	digest, err := m.Digest()
	if err != nil {
		return "", err
	}
	if !approval.Confirmed || !approval.Quiescent || approval.Root != a.snapshot.Root || approval.ManifestDigest != digest || digest != a.snapshot.ManifestDigest || approval.DestinationPolicyDigest != PolicyDigest() || a.snapshot.DestinationPolicyDigest != PolicyDigest() || approval.StagingPolicyDigest != StagingPolicyDigest() || a.snapshot.Namespace != "workspace-"+m.WorkspaceID {
		return "", ErrApproval
	}
	return digest, nil
}

func stageFresh(ctx context.Context, a *Admission, root *os.File, m handoff.Export, deps stageDeps) error {
	if err := revalidate(ctx, root, a.snapshot.Root, a.chain); err != nil {
		return err
	}
	sample, err := deps.probe(ctx, root, a.chain[len(a.chain)-1])
	if err != nil {
		return err
	}
	if sample.fingerprint != a.fingerprint || sample.filesystem != a.snapshot.Filesystem || sample.profile != a.snapshot.Profile || sample.dataDevice != a.snapshot.DataDevice || sample.namespaceDevice != a.snapshot.NamespaceDevice {
		return ErrChanged
	}
	req, err := PlanResources(m, sample.capacity.AllocationUnit)
	if err != nil {
		return err
	}
	if req != a.snapshot.Requirements {
		return ErrChanged
	}
	if err := checkStorageCapacity(req, sample); err != nil {
		return err
	}
	return revalidate(ctx, root, a.snapshot.Root, a.chain)
}

func phase(ctx context.Context, deps stageDeps, name string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if deps.checkpoint != nil {
		if err := deps.checkpoint(name); err != nil {
			return err
		}
	}
	return ctx.Err()
}

func stage(ctx context.Context, a *Admission, m handoff.Export, approval StageApproval, in io.Reader, deps stageDeps) (result StageResult, err error) {
	return stageWithDecoder(ctx, a, m, approval, func(expected transfer.Expected) (*transfer.Decoder, error) { return transfer.Open(ctx, in, expected) }, deps)
}

// Only Receive can supply its exclusively owned untouched decoder. This is not
// a public decoded-stream or alternate-proof backend.
func stageWithDecoder(ctx context.Context, a *Admission, m handoff.Export, approval StageApproval, open func(transfer.Expected) (*transfer.Decoder, error), deps stageDeps) (result StageResult, err error) {
	result = StageResult{Contract: "ygg.handoff.destination-stage.v1", Disposition: "refused", Creation: "not_attempted", Transfer: "not_attempted", Publication: "not_attempted"}
	if a == nil || a.file == nil {
		return result, ErrUnsafe
	}
	root := a.file
	a.file = nil
	result.Namespace = a.snapshot.Namespace
	var ns, source, proc *os.File
	created, published := false, false
	defer func() {
		for _, file := range []*os.File{proc, source, ns, root} {
			if file != nil {
				if closeErr := deps.io.close(file); closeErr != nil && err == nil {
					err = ErrIO
				}
			}
		}
		if err == nil && ctx != nil {
			err = ctx.Err()
		}
		if err != nil {
			result.Receipt = nil
			if published {
				result.Disposition = "publication_unknown"
				result.Publication = "visible_unconfirmed"
				err = errors.Join(ErrPublication, err)
			} else if created {
				result.Disposition = "partial"
			}
		}
	}()
	if ctx == nil {
		return result, ErrUnsafe
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	digest, err := stagingApprovalValid(a, m, approval)
	if err != nil {
		return result, err
	}
	m.Files = append([]handoff.File{}, m.Files...)
	expected := transfer.Expected{OperationID: m.OperationID, WorkspaceID: m.WorkspaceID, Incarnation: m.Incarnation, PolicyDigest: m.PolicyDigest, ManifestDigest: digest}
	decoder, err := open(expected)
	if err != nil {
		return result, err
	}
	if !reflect.DeepEqual(decoder.Manifest(), m) {
		return result, ErrManifest
	}
	if err := stageFresh(ctx, a, root, m, deps); err != nil {
		return result, err
	}
	if err := namespaceAdmission(root, result.Namespace); err != nil {
		if errors.Is(err, ErrNamespace) {
			result.Disposition = "existing_workspace"
		}
		return result, err
	}
	proc, err = openStageProc()
	if err != nil {
		return result, err
	}
	if err := phase(ctx, deps, "before_create"); err != nil {
		return result, err
	}
	if err := unix.Mkdirat(int(root.Fd()), result.Namespace, 0700); err != nil {
		if errors.Is(err, unix.EEXIST) {
			result.Disposition = "existing_workspace"
			return result, ErrNamespace
		}
		return result, ErrIO
	}
	created = true
	result.Creation = "created"
	result.Disposition = "partial"
	fd, err := unix.Openat(int(root.Fd()), result.Namespace, directoryFlags, 0)
	if err != nil {
		return result, ErrIO
	}
	ns = os.NewFile(uintptr(fd), "stage-namespace")
	rootState := a.chain[len(a.chain)-1]
	nsState, err := stageStateOf(ns)
	if err != nil {
		return result, err
	}
	if !validStageState(nsState, rootState, true, 0700) {
		return result, ErrUnsafe
	}
	if err := phase(ctx, deps, "namespace_created"); err != nil {
		return result, err
	}
	if err := stageMembers(ns, map[string]bool{}, deps.io); err != nil {
		return result, err
	}
	controls := map[string]stageControl{}
	intent, _ := json.Marshal(stageIntent{"ygg.handoff.destination-intent.v1", m.OperationID, m.WorkspaceID, m.Incarnation, digest, m.PolicyDigest, PolicyDigest(), StagingPolicyDigest()})
	manifest, _ := json.Marshal(m)
	for _, record := range []struct {
		name string
		data []byte
	}{{"intent.json", intent}, {"manifest.json", manifest}} {
		state, err := createStageRecord(ns, record.name, record.data, rootState, deps.io)
		if err != nil {
			return result, err
		}
		controls[record.name] = stageControl{record.data, state}
	}
	if deps.io.sync(ns) != nil || deps.io.sync(root) != nil {
		return result, ErrIO
	}
	if err := phase(ctx, deps, "intent_durable"); err != nil {
		return result, err
	}
	source, sourceState, err := createStageDir(ns, "source", rootState, deps.io)
	if err != nil {
		return result, err
	}
	tree := makeStageTree(m)
	tree.state = sourceState
	if deps.io.sync(ns) != nil {
		return result, ErrIO
	}
	result.Transfer = "incomplete"
	for _, file := range m.Files {
		if err := phase(ctx, deps, "before_file"); err != nil {
			return result, err
		}
		if err := writeStageFile(ctx, source, tree, file, decoder, rootState, deps.io); err != nil {
			return result, err
		}
		if err := phase(ctx, deps, "file_written"); err != nil {
			return result, err
		}
	}
	verification, err := decoder.Finish()
	if err != nil {
		return result, err
	}
	result.Transfer = "verified"
	if err := phase(ctx, deps, "stream_verified"); err != nil {
		return result, err
	}
	buffer := make([]byte, transfer.BufferBytes)
	if err := verifyStageTree(ctx, source, tree, rootState, proc, deps.io, buffer, true); err != nil {
		return result, err
	}
	if err := phase(ctx, deps, "tree_verified"); err != nil {
		return result, err
	}
	verifiedData, _ := json.Marshal(struct {
		Contract     string            `json:"contract"`
		Disposition  string            `json:"disposition"`
		Verification transfer.Verified `json:"verification"`
	}{"ygg.handoff.tree-verified.v1", "tree_verified", verification})
	verifiedState, err := createStageRecord(ns, "verified.json", verifiedData, rootState, deps.io)
	if err != nil {
		return result, err
	}
	controls["verified.json"] = stageControl{verifiedData, verifiedState}
	if deps.io.sync(ns) != nil {
		return result, ErrIO
	}
	if err := phase(ctx, deps, "before_publication"); err != nil {
		return result, err
	}
	if err := verifyStageControls(ctx, ns, controls, rootState, proc, deps.io, buffer); err != nil {
		return result, err
	}
	if err := verifyStageTree(ctx, source, tree, rootState, proc, deps.io, buffer, false); err != nil {
		return result, err
	}
	if err := verifyStageBindings(root, ns, result.Namespace, nsState, sourceState, rootState, deps.io); err != nil {
		return result, err
	}
	if err := stageFresh(ctx, a, root, m, deps); err != nil {
		return result, err
	}
	receipt := WorkspaceReceipt{Contract: "ygg.handoff.workspace-receipt.v1", Version: 1, Disposition: "receiver_ready", OperationID: m.OperationID, WorkspaceID: m.WorkspaceID, Incarnation: m.Incarnation, PolicyDigest: m.PolicyDigest, ManifestDigest: digest, DestinationPolicyDigest: PolicyDigest(), StagingPolicyDigest: StagingPolicyDigest(), Files: verification.Files, Bytes: verification.Bytes}
	readyData, _ := json.Marshal(receipt)
	readyState, visible, pubErr := publishStageReady(ctx, ns, readyData, rootState, proc, deps.io, buffer, func(name string) error { return phase(ctx, deps, name) })
	published = visible
	if visible {
		result.Publication = "visible_unconfirmed"
	}
	if pubErr != nil {
		return result, pubErr
	}
	controls["ready.json"] = stageControl{readyData, readyState}
	if err := verifyStageControls(ctx, ns, controls, rootState, proc, deps.io, buffer); err != nil {
		return result, err
	}
	if err := verifyStageTree(ctx, source, tree, rootState, proc, deps.io, buffer, false); err != nil {
		return result, err
	}
	if err := verifyStageBindings(root, ns, result.Namespace, nsState, sourceState, rootState, deps.io); err != nil {
		return result, err
	}
	if err := revalidate(ctx, root, a.snapshot.Root, a.chain); err != nil {
		return result, err
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	result.Disposition = "receiver_ready"
	result.Publication = "acknowledged"
	result.Receipt = &receipt
	return result, nil
}

func writeStageFile(ctx context.Context, source *os.File, tree *stageNode, file handoff.File, decoder *transfer.Decoder, root rootSignature, ops stageIO) (err error) {
	parts := strings.Split(file.Path, "/")
	parent := source
	node := tree
	owned := false
	defer func() {
		if owned {
			if ops.close(parent) != nil && err == nil {
				err = ErrIO
			}
		}
	}()
	for _, part := range parts[:len(parts)-1] {
		child := node.children[part]
		var next *os.File
		if child.state.sig.ino == 0 {
			var state stageState
			next, state, err = createStageDir(parent, part, root, ops)
			if err != nil {
				return err
			}
			child.state = state
		} else {
			next, err = stageOpenDir(parent, part, child.state, root)
			if err != nil {
				return err
			}
		}
		if owned {
			if ops.close(parent) != nil {
				ops.close(next)
				owned = false
				return ErrIO
			}
		}
		parent = next
		owned = true
		node = child
	}
	name := parts[len(parts)-1]
	fd, err := unix.Openat(int(parent.Fd()), name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if err != nil {
		return ErrIO
	}
	handle := os.NewFile(uintptr(fd), "stage-source-file")
	defer func() {
		if ops.close(handle) != nil && err == nil {
			err = ErrIO
		}
	}()
	if ops.chmod(handle, 0600) != nil {
		return ErrIO
	}
	initial, err := stageStateOf(handle)
	if err != nil {
		return err
	}
	if !validStageState(initial, root, false, 0600) || initial.size != 0 {
		return ErrUnsafe
	}
	if err := decoder.ReadFile(stageWriter{handle, ops}); err != nil {
		return err
	}
	mode := os.FileMode(0600)
	if file.Mode == handoff.Executable {
		mode = 0700
	}
	if ops.chmod(handle, mode) != nil || ops.sync(handle) != nil {
		return ErrIO
	}
	state, err := stageStateOf(handle)
	if err != nil {
		return err
	}
	expectedSig := initial.sig
	expectedSig.mode = unix.S_IFREG | uint32(mode)
	if state.sig != expectedSig || !validStageState(state, root, false, uint32(mode)) || state.size != file.Size {
		return ErrChanged
	}
	node.children[name].state = state
	return ctx.Err()
}

func verifyStageControls(ctx context.Context, ns *os.File, controls map[string]stageControl, root rootSignature, proc *os.File, ops stageIO, buffer []byte) error {
	names := map[string]bool{"source": true}
	for name, record := range controls {
		names[name] = true
		sum := sha256.Sum256(record.data)
		expected := handoff.File{Path: name, Size: int64(len(record.data)), SHA256: hex.EncodeToString(sum[:]), Mode: handoff.Regular}
		if err := verifyStageRegular(ctx, ns, name, record.state, expected, root, proc, ops, buffer, true); err != nil {
			return err
		}
	}
	return stageMembers(ns, names, ops)
}

func verifyStageBindings(root, ns *os.File, name string, nsState, sourceState stageState, identity rootSignature, ops stageIO) error {
	opened, err := stageOpenDir(root, name, nsState, identity)
	if err != nil {
		return err
	}
	if ops.close(opened) != nil {
		return ErrIO
	}
	opened, err = stageOpenDir(ns, "source", sourceState, identity)
	if err != nil {
		return err
	}
	if ops.close(opened) != nil {
		return ErrIO
	}
	return nil
}
