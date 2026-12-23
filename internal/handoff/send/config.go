// Package send provides explicit CLI-facing send review orchestration. Offline
// previews do no I/O. Approved probes may invoke SSH, including trusted SSH config
// hooks. Neither saved reviews nor approvals enable native execution qualification.
package send

import (
	"encoding/json"
	"errors"
	"path"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/sshpeer"
	"yggdrasil/internal/handoff/start"
)

const (
	ConfigContract  = "ygg.handoff.ssh-config.v1"
	PreviewContract = "ygg.handoff.send-preview.v1"
	ReviewContract  = "ygg.handoff.send-review.v1"
	Version         = 1
	MaxConfigBytes  = 64 << 10
	MaxReviewBytes  = 256 << 10
)

var (
	ErrRequest    = errors.New("invalid bounded send request")
	ErrConfig     = errors.New("invalid closed send transport configuration")
	ErrApproval   = errors.New("fresh exact send confirmation and acknowledgment required")
	ErrStale      = errors.New("send review or current selections changed")
	ErrLocalReady = errors.New("acknowledged local readiness unavailable")
	ErrFile       = errors.New("unsafe or unavailable external send input")
	ErrPeer       = errors.New("send peer inspection refused")
	ErrBounds     = errors.New("send input bound exceeded")
	uuid          = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
	hexDigest     = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// Config is a closed selection, not command text or an SSH option surface. Every
// JSON member is required, including auth_socket when explicitly disabled ("").
type Config struct {
	Contract           string `json:"contract"`
	Version            int    `json:"version"`
	Machine            string `json:"machine"`
	SSHPath            string `json:"ssh_path"`
	SSHDigest          string `json:"ssh_digest"`
	RemoteHelperPath   string `json:"remote_helper_path"`
	RemoteHelperDigest string `json:"remote_helper_digest"`
	WorkDir            string `json:"work_dir"`
	HomeDir            string `json:"home_dir"`
	AuthSocket         string `json:"auth_socket"`
	JournalRoot        string `json:"journal_root"`
}

func (c Config) SSHConfig() sshpeer.Config {
	return sshpeer.Config{SSHPath: c.SSHPath, SSHDigest: c.SSHDigest,
		RemoteHelperPath: c.RemoteHelperPath, RemoteHelperDigest: c.RemoteHelperDigest,
		WorkDir: c.WorkDir, HomeDir: c.HomeDir, AuthSocket: c.AuthSocket}
}

func validPath(s string, root bool) bool {
	if len(s) == 0 || len(s) > 4096 || !utf8.ValidString(s) || s[0] != '/' || (!root && s == "/") || path.Clean(s) != s || strings.ContainsRune(s, '\\') {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return false
		}
	}
	return true
}

func within(file, root string) bool {
	fold := cases.Fold()
	file = norm.NFC.String(fold.String(norm.NFC.String(file)))
	root = norm.NFC.String(fold.String(norm.NFC.String(root)))
	return file == root || strings.HasPrefix(file, root+"/")
}

func overlap(a, b string) bool { return within(a, b) || within(b, a) }

func profileRoots(p start.Profile) []string {
	return []string{p.SourceDir, p.WorktreeParent, p.OperationRoot, p.LifecycleStateRoot, p.LifecycleDataRoot}
}

func localRoots(in Inputs) []string     { return append(profileRoots(in.Profile), in.Transport.WorkDir) }
func protectedRoots(in Inputs) []string { return append(localRoots(in), in.Transport.JournalRoot) }

// Validate is pure. Home may contain projects; remote paths inhabit a different
// namespace. No artifact, home, work or journal existence is checked here.
func (c Config) Validate(p start.Profile) error {
	if err := p.Validate(); err != nil {
		return errors.Join(ErrConfig, err)
	}
	if c.Contract != ConfigContract || c.Version != Version || !start.ValidMachine(c.Machine) || c.Machine != p.Remote.SSHHost ||
		!hexDigest.MatchString(c.SSHDigest) || !hexDigest.MatchString(c.RemoteHelperDigest) {
		return ErrConfig
	}
	for _, s := range []string{c.SSHPath, c.RemoteHelperPath, c.WorkDir, c.JournalRoot} {
		if !validPath(s, false) {
			return ErrConfig
		}
	}
	if !validPath(c.HomeDir, true) || c.AuthSocket != "" && !validPath(c.AuthSocket, false) {
		return ErrConfig
	}
	if overlap(c.WorkDir, c.JournalRoot) {
		return ErrConfig
	}
	for _, root := range profileRoots(p) {
		if overlap(c.WorkDir, root) || overlap(c.JournalRoot, root) {
			return ErrConfig
		}
	}
	// Coordinator roots use the portable handoff path grammar as well. The
	// remote root is checked for shape only, never compared to local paths.
	for _, root := range append(profileRoots(p), c.WorkDir, c.JournalRoot, p.Remote.Root) {
		if handoff.ValidatePaths([]string{strings.TrimPrefix(root, "/")}) != nil {
			return ErrConfig
		}
	}
	data, err := json.Marshal(c)
	if err != nil || len(data) > MaxConfigBytes {
		return errors.Join(ErrConfig, ErrBounds)
	}
	return nil
}
