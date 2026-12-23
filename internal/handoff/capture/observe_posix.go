//go:build linux || darwin

package capture

import (
	"context"
	"crypto/sha256"
	"os"
	"slices"
	"strings"
	"syscall"

	"yggdrasil/internal/handoff"
)

// A proof includes the root, every existing relative ancestor and, for Present,
// the leaf. Full states intentionally include directory mtime/ctime: restoring a
// missing name after a create/remove must not preserve an absence proof.
type observationProof struct {
	states  []nativeState
	missing int // -1 for a present regular leaf; otherwise the missing component
}

func (p observationProof) equal(other observationProof) bool {
	return p.missing == other.missing && slices.Equal(p.states, other.states)
}

func observePlatform(ctx context.Context, selected Selection, approval Approval) ([]handoff.Observation, error) {
	if !platformQualified {
		return nil, ErrUnsupported
	}
	return nativeObserveAffected(ctx, selected, approval, captureSettings{
		fileBytes: handoff.MaxFileBytes, totalBytes: handoff.MaxTotalBytes,
	})
}

// nativeObserveAffected has a per-call deterministic test seam, never a public callback
// or runtime limit override. Keep entry validation here as well for fixture use.
func nativeObserveAffected(ctx context.Context, selected Selection, approval Approval, settings captureSettings) (result []handoff.Observation, err error) {
	if ctx == nil {
		return nil, ErrSelection
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := validateSelection(selected, approval); err != nil {
		return nil, err
	}
	root, err := observeOpenRoot(ctx, selected.Root.Path)
	if err != nil {
		return nil, err
	}
	defer func() {
		if closeErr := root.file.Close(); closeErr != nil {
			result, err = nil, ErrIO
		}
	}()
	return observeUsingRoot(ctx, selected, approval, settings, root)
}

// observeUsingRoot borrows root; the caller retains descriptor ownership.
func observeUsingRoot(ctx context.Context, selected Selection, approval Approval, settings captureSettings, root *sourceRoot) (result []handoff.Observation, err error) {
	if root.identity() != selected.Root.Identity {
		return nil, ErrChanged
	}
	if settings.checkpoint != nil {
		settings.checkpoint("root-open", 0, "")
	}
	result = make([]handoff.Observation, len(selected.Paths))
	proofs := make([]observationProof, len(result))
	records := make([]observed, len(result))
	for i, path := range selected.Paths {
		result[i] = handoff.Observation{Path: path, State: handoff.Unknown}
	}
	buffer := make([]byte, 64<<10)
	var actual int64
	var uncertainCleanup bool
	for pass := 1; pass <= 2; pass++ {
		var declared int64
		for i, path := range selected.Paths {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if err := root.observeVerify(ctx); err != nil {
				return nil, err
			}
			if pass == 2 && result[i].State == handoff.Unknown {
				continue
			}
			proof, probeErr := root.observeProbe(ctx, path)
			if probeErr == ErrIO || ctx.Err() != nil {
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				return nil, ErrIO
			}
			if probeErr != nil || (pass == 2 && !proof.equal(proofs[i])) {
				result[i].State, result[i].File = handoff.Unknown, nil
				continue
			}
			if settings.checkpoint != nil {
				settings.checkpoint("after-probe", pass, path)
			}
			if proof.missing >= 0 {
				if pass == 1 {
					proofs[i] = proof
					result[i].State = handoff.Absent
				}
				continue
			}
			record, readErr := root.read(ctx, path, pass, buffer, &actual, &declared, settings)
			if readErr == handoff.ErrLimitExceeded || ctx.Err() != nil {
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				return nil, readErr
			}
			leaf, leafErr := leafState(proof.states[len(proof.states)-1], root.state.dev)
			// ErrIO can mean unreadable bytes or failed close; existing capture
			// failure paths can also coalesce cleanup with unsafe/changed errors.
			// Mark the whole report Unknown if a reused reader failed, rather
			// than publishing any potentially clean subset after a close failure.
			if readErr != nil {
				uncertainCleanup = true
			}
			if readErr != nil || leafErr != nil || record.state != leaf || (pass == 2 && records[i] != record) {
				result[i].State, result[i].File = handoff.Unknown, nil
				continue
			}
			if pass == 1 {
				proofs[i], records[i] = proof, record
				file := record.file
				result[i].State, result[i].File = handoff.Present, &file
			}
		}
		if settings.checkpoint != nil {
			settings.checkpoint("after-pass", pass, "")
		}
		// Resample every earlier path after later reads, including all absence
		// ancestor timestamps. Unknown is sticky for the remainder of the call.
		for i, path := range selected.Paths {
			if result[i].State == handoff.Unknown {
				continue
			}
			proof, probeErr := root.observeProbe(ctx, path)
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if probeErr == ErrIO {
				return nil, ErrIO
			}
			if probeErr != nil || !proof.equal(proofs[i]) {
				result[i].State, result[i].File = handoff.Unknown, nil
				continue
			}
			if result[i].State == handoff.Present {
				if verifyErr := root.verifyLocation(ctx, path, records[i]); verifyErr != nil {
					if ctx.Err() != nil {
						return nil, ctx.Err()
					}
					if verifyErr == ErrIO {
						return nil, ErrIO
					}
					uncertainCleanup = true
					result[i].State, result[i].File = handoff.Unknown, nil
				}
			}
		}
		if err := root.observeVerify(ctx); err != nil {
			return nil, err
		}
	}
	if uncertainCleanup {
		for i := range result {
			result[i].State, result[i].File = handoff.Unknown, nil
		}
	}
	files := make([]handoff.File, 0, len(result))
	for _, observation := range result {
		if observation.File != nil {
			files = append(files, *observation.File)
		}
	}
	if err := handoff.ValidateInventory(files); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return result, nil
}

func (root *sourceRoot) observeVerify(ctx context.Context) (err error) {
	fresh, err := observeOpenRoot(ctx, root.path)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err == ErrIO {
			return ErrIO
		}
		return ErrChanged
	}
	defer func() {
		if closeErr := fresh.file.Close(); closeErr != nil {
			err = ErrIO
		}
	}()
	if fresh.chain != root.chain || fresh.state != root.state {
		return ErrChanged
	}
	return nil
}

// The root walk matches openRoot's approval/identity semantics, but checks every
// owned descriptor close even on failure. System ancestors above the selected
// root are identity-bound, not required to be user-owned (e.g. / and /home).
func observeOpenRoot(ctx context.Context, path string) (_ *sourceRoot, err error) {
	current, err := openRootDirectory()
	if err != nil {
		return nil, err
	}
	keep := false
	defer func() {
		if !keep {
			if closeErr := current.Close(); closeErr != nil {
				err = ErrIO
			}
		}
	}()
	h := sha256.New()
	state, err := stat(current)
	if err != nil {
		return nil, err
	}
	writeDirectory(h, directory(state))
	for _, part := range strings.Split(strings.TrimPrefix(path, "/"), "/") {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		next, openErr := observeOpenDirectory(int(current.Fd()), part)
		if openErr != nil {
			return nil, ErrUnsafe
		}
		closeErr := current.Close()
		current = next
		if closeErr != nil {
			return nil, ErrIO
		}
		state, err = stat(current)
		if err != nil {
			return nil, err
		}
		writeDirectory(h, directory(state))
	}
	if !directory(state).owned() {
		return nil, ErrUnsafe
	}
	keep = true
	return &sourceRoot{file: current, path: path, chain: fingerprint(h), state: directory(state)}, nil
}

// observeProbe never data-opens a leaf. Every directory remains held until its
// complete state has been resampled and the missing component checked again.
// Raw syscall errors stay private; only exact ENOENT below a validated parent is
// absence. In particular ENOTDIR, EACCES and ELOOP are not absence evidence.
func (root *sourceRoot) observeProbe(ctx context.Context, path string) (proof observationProof, err error) {
	held := []*os.File{root.file}
	defer func() {
		for i := len(held) - 1; i > 0; i-- {
			if closeErr := held[i].Close(); closeErr != nil {
				proof, err = observationProof{}, ErrIO
			}
		}
	}()
	state, err := stat(root.file)
	if err != nil {
		return observationProof{}, err
	}
	if directory(state) != root.state || !directory(state).owned() {
		return observationProof{}, ErrChanged
	}
	proof = observationProof{states: []nativeState{state}, missing: -1}
	parts := strings.Split(path, "/")
	for i, part := range parts {
		if err := ctx.Err(); err != nil {
			return observationProof{}, err
		}
		parent := held[len(held)-1]
		state, lookupErr := pathStatAt(parent, part)
		if lookupErr == syscall.ENOENT {
			proof.missing = i
			break
		}
		if lookupErr != nil {
			return observationProof{}, ErrUnsafe
		}
		if i == len(parts)-1 {
			if _, err := leafState(state, root.state.dev); err != nil {
				return observationProof{}, err
			}
			proof.states = append(proof.states, state)
			break
		}
		if !directory(state).owned() || state.dev != root.state.dev {
			return observationProof{}, ErrUnsafe
		}
		next, openErr := observeOpenDirectory(int(parent.Fd()), part)
		if openErr != nil {
			// A lookup/open disagreement is instability, not positive absence.
			return observationProof{}, ErrChanged
		}
		held = append(held, next)
		opened, statErr := stat(next)
		if statErr != nil {
			return observationProof{}, statErr
		}
		if opened != state {
			return observationProof{}, ErrChanged
		}
		proof.states = append(proof.states, state)
	}
	if proof.missing >= 0 {
		if _, lookupErr := pathStatAt(held[len(held)-1], parts[proof.missing]); lookupErr != syscall.ENOENT {
			return observationProof{}, ErrChanged
		}
	}
	for i, file := range held {
		if err := ctx.Err(); err != nil {
			return observationProof{}, err
		}
		fresh, statErr := stat(file)
		if statErr != nil {
			return observationProof{}, statErr
		}
		if fresh != proof.states[i] {
			return observationProof{}, ErrChanged
		}
	}
	return proof, nil
}
