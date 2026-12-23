package localpeer

import (
	"context"
	"strings"
	"time"

	"yggdrasil/internal/handoff/helper"
	"yggdrasil/internal/handoff/peer"
)

// Invocation is a trusted adapter's process specification, not CLI or wire input.
// Args excludes argv0. Env is the complete environment, including when empty.
// Each list is limited to 256 entries and 64 KiB including terminating NULs.
// Environment names must match [A-Za-z_][A-Za-z0-9_]* and be unique.
type Invocation struct {
	Args   []string
	Env    []string
	Budget time.Duration
}

// InspectPinned verifies a local executable and acquires/releases its work lease
// within a maximum 30-second context. It only reads local artifacts and the native
// observation facility; it never launches a child or accesses source/network.
// Linux amd64/arm64 and Darwin arm64 are supported. This does not construct a
// typed localpeer.Peer or grant native qualification or remote peer authority.
func InspectPinned(ctx context.Context, config Config) error {
	return inspectPinnedPlatform(ctx, config)
}

// LaunchPinned launches Config.HelperPath with argv0 set to that validated path using
// the existing native artifact verifier and exclusively leased existing WorkDir.
// Config.Identity describes local executable provenance only, not a remote peer.
// Only the executable is digest-pinned; dynamic loader dependencies are not.
// A real argv0 permits trusted programs such as SSH to invoke themselves; such
// later named-path launches still require stable artifacts and ancestors.
// Darwin arm64 also executes the initial verified named path, not an open file
// descriptor: cooperating writers must keep that artifact and its ancestors
// stable throughout verification/launch. Revalidation is not a writer sandbox.
// Trusted adapters (including sshpeer) own argv/env restrictions: existing aliases,
// configuration and environment effects are NOT sandboxed by this launcher.
// Args and Env are cloned, not normalized, and must not be mutated during this call.
// A nonnil session returned with an error still owns cleanup and must be joined
// with Wait or Abort. Process ownership supports Linux amd64/arm64 and Darwin
// arm64; typed localpeer transport availability is unchanged (Linux only).
func LaunchPinned(ctx context.Context, config Config, invocation Invocation) (peer.Session, error) {
	return launchPinnedPlatform(ctx, config, invocation)
}

func validateInvocation(ctx context.Context, invocation Invocation) error {
	if ctx == nil {
		return ErrRequest
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if invocation.Budget <= 0 || invocation.Budget > helper.AttemptTimeout {
		return ErrRequest
	}
	for _, list := range [][]string{invocation.Args, invocation.Env} {
		if len(list) > 256 {
			return ErrRequest
		}
		total := 0
		for _, entry := range list {
			if len(entry) >= (64<<10)-total || strings.IndexByte(entry, 0) >= 0 {
				return ErrRequest
			}
			total += len(entry) + 1
		}
	}
	seen := make(map[string]bool, len(invocation.Env))
	for _, entry := range invocation.Env {
		name, _, ok := strings.Cut(entry, "=")
		if !ok || name == "" || seen[name] {
			return ErrRequest
		}
		for i := 0; i < len(name); i++ {
			b := name[i]
			if !((b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_' || (i > 0 && b >= '0' && b <= '9')) {
				return ErrRequest
			}
		}
		seen[name] = true
	}
	return nil
}
