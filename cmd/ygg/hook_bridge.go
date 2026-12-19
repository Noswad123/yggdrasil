package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"yggdrasil/internal/hookbridge"
	"yggdrasil/internal/store"
	"yggdrasil/internal/strictjson"
	"yggdrasil/internal/worktree"
)

func runHookBridge(args []string, dir, dataRoot string, out, stderr io.Writer) int {
	refuse := func() int {
		fmt.Fprintln(stderr, "ygg: controlled hook handling refused; no automatic attachment attempted")
		return 1
	}
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		return refuse()
	}
	if len(args) == 2 && args[0] == "capabilities" && args[1] == "--json" {
		if err := json.NewEncoder(out).Encode(hookbridge.Capabilities()); err != nil {
			return 1
		}
		return 0
	}
	if len(args) < 1 || args[0] != "defer" {
		return refuse()
	}
	if err := validateHookDeferral(args[1:], dir, dataRoot); err != nil {
		return refuse()
	}
	return 0 // No private manager, config, lock, exclude or attachment call.
}

func validateHookDeferral(args []string, dir, dataRoot string) error {
	encoded, present := os.LookupEnv(hookbridge.EnvKey)
	if !present {
		return hookbridge.ErrContext
	}
	control, err := hookbridge.Decode(encoded, time.Now())
	if err != nil {
		return hookbridge.ErrContext
	}
	f := flags("ygg hook-bridge defer", io.Discard)
	common := f.String("common-dir", "", "expected physical common repository")
	if f.Parse(args) != nil || f.NArg() != 3 || !validHookObjectID(f.Arg(0)) || f.Arg(2) != "1" || f.Arg(1) != control.BaseCommit {
		return hookbridge.ErrContext
	}
	if *common != control.CommonDir || dataRoot != control.DataRoot || !filepath.IsAbs(dataRoot) {
		return hookbridge.ErrContext
	}
	actualTarget, err := worktree.CanonicalPath(dir)
	if err != nil || actualTarget != control.Target {
		return hookbridge.ErrContext
	}
	deadline := time.UnixMilli(control.DeadlineUnixMS)
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	ctx, cancelProbe := context.WithTimeout(ctx, 3*time.Second)
	defer cancelProbe()
	snapshot, err := worktree.Discover(ctx, actualTarget)
	if err != nil || snapshot.Repository.SourceDir != actualTarget || snapshot.Repository.CommonDir != control.CommonDir {
		return hookbridge.ErrContext
	}
	commonID, err := worktree.PathIdentity(snapshot.Repository.CommonDir)
	if err != nil || commonID != control.CommonIdentity {
		return hookbridge.ErrContext
	}
	var consent store.AttachmentConsent
	if strictjson.Decode(control.Consent, &consent) != nil || store.ValidateConsentScope(consent, control.CommonDir, dataRoot, commonID) != nil {
		return hookbridge.ErrContext
	}
	found := false
	for _, c := range snapshot.Checkouts {
		if c.Path == actualTarget && c.Available && !c.Prunable && !c.Bare && c.Head == control.BaseCommit {
			found = true
		}
	}
	if !found || time.Now().UnixMilli() >= control.DeadlineUnixMS {
		return hookbridge.ErrContext
	}
	return nil
}

// A newly created worktree reports an all-zero old object ID. Validate its
// shape, not object existence, for both SHA-1 and SHA-256 repositories.
func validHookObjectID(value string) bool {
	if len(value) != 40 && len(value) != 64 {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}
