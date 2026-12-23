// Package capture observes explicitly approved local source metadata and hashes,
// and can stream an approved file to an unpublished caller-owned sink.
// It never walks unselected directories, owns retained payloads, invokes Git/SSH,
// discovers policy, executes application code or writes source. Linux is qualified
// within its documented scope; Darwin arm64 is enabled following scoped native
// fixture review and owner selection. Darwin Intel/other platforms fail closed,
// without pathname fallbacks. Availability is not source approval or CLI wiring.
package capture

import (
	"context"
	"errors"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"yggdrasil/internal/handoff"
)

var (
	ErrUnsupported = errors.New("source capture unsupported on this platform")
	ErrSelection   = errors.New("invalid explicit source selection")
	ErrUnsafe      = errors.New("source unavailable or unsafe")
	ErrChanged     = errors.New("source changed during capture")
	ErrIO          = errors.New("source capture I/O failed")
	identityShape  = regexp.MustCompile(`^[0-9a-f]{1,16}:[0-9a-f]{1,16}$`)
	digestShape    = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// RootRef is local planning metadata, not authentication or a portable manifest.
// Obtain it with InspectRoot before reviewing the exact Selection. Fresh Capture
// rechecks it; a replaced root cannot inherit approval just by keeping its path.
type RootRef struct {
	Path     string
	Identity string
}

type Selection struct {
	Root     RootRef
	Paths    []string
	Excluded []string
}

// Approval MUST be fresh trusted LOCAL input, bound to the inspected root, exact
// selection and exclusions. No decoder accepts it from a remote manifest. This
// package cannot prove the caller's approval provenance or configuration freshness.
type Approval struct {
	Approved     bool
	Root         RootRef
	PolicyDigest string
	Paths        []string
	Excluded     []string
}

// Result retains no source bytes, descriptors, callbacks or apply authority.
// Later payload production must verify its actual bytes again, not trust live paths.
type Result struct {
	Root         RootRef
	PolicyDigest string
	Files        []handoff.File
}

// InspectRoot reads directory metadata only. No source file is opened or selected.
// Root must use an explicit absolute physical spelling, not symlink resolution.
func InspectRoot(path string) (RootRef, error) {
	if !validRootPath(path) {
		return RootRef{}, ErrSelection
	}
	return inspectPlatform(path)
}

// Capture performs two full bounded reads of the explicit selection. Cooperating
// writers must be quiescent. Sampled revalidation is not an atomic tree snapshot,
// hostile-same-user sandbox or universally interruptible I/O on arbitrary mounts.
func Capture(ctx context.Context, selected Selection, approval Approval) (Result, error) {
	if ctx == nil {
		return Result{}, ErrSelection
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	if err := validateSelection(selected, approval); err != nil {
		return Result{}, err
	}
	// The backend never retains caller-owned slices after return. Stable inputs
	// during a call are a caller requirement, not a lock against concurrent mutation.
	return capturePlatform(ctx, selected, approval)
}

func validRootPath(path string) bool {
	if path == "/" || len(path) > handoff.MaxPathBytes || !utf8.ValidString(path) || !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return false
	}
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	if len(parts) > handoff.MaxPathDepth {
		return false
	}
	for _, part := range parts {
		// A caller must not evade the relative-path Git exclusion by choosing
		// .git itself (or a subtree) as the source root.
		if len(part) > handoff.MaxComponentBytes || strings.EqualFold(part, ".git") {
			return false
		}
		for _, r := range part {
			if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
				return false
			}
		}
	}
	return true
}

func equalPaths(a, b []string) bool {
	if a == nil || b == nil || len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func validateSelection(selected Selection, approval Approval) error {
	if !validRootPath(selected.Root.Path) || !identityShape.MatchString(selected.Root.Identity) {
		return ErrSelection
	}
	if err := handoff.ValidatePaths(selected.Paths); err != nil {
		return err
	}
	if err := handoff.ValidatePaths(selected.Excluded); err != nil {
		return err
	}
	if !approval.Approved || approval.Root != selected.Root || !digestShape.MatchString(approval.PolicyDigest) || !equalPaths(approval.Paths, selected.Paths) || !equalPaths(approval.Excluded, selected.Excluded) {
		return handoff.ErrPolicyRefused
	}
	// Exclusions are prefix rules on component boundaries with the same portable
	// Unicode/case comparison as manifests; no quadratic selection x policy loop.
	excluded := make(map[string]bool, len(selected.Excluded))
	for _, path := range selected.Excluded {
		key, err := handoff.PathKey(path)
		if err != nil {
			return err
		}
		excluded[key] = true
	}
	for _, path := range selected.Paths {
		key, err := handoff.PathKey(path)
		if err != nil {
			return err
		}
		for {
			if excluded[key] {
				return handoff.ErrPolicyRefused
			}
			index := strings.LastIndexByte(key, '/')
			if index < 0 {
				break
			}
			key = key[:index]
		}
	}
	return nil
}
