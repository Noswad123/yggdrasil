//go:build linux && (amd64 || arm64)

package capture

import (
	"context"
	"io"
	"os"
	"sync"

	"golang.org/x/sys/unix"

	"yggdrasil/internal/handoff"
)

// HeldRoot owns a private duplicate of a source directory descriptor. It must not
// be copied. Operations, including Close, are serialized. Cancellation and Close
// are cooperative: neither can interrupt an arbitrary kernel call or writer.
// Writers must remain quiescent; this is not an atomic snapshot or sandbox.
type HeldRoot struct {
	mu       sync.Mutex
	root     *sourceRoot
	ref      RootRef
	closeErr error
}

// OpenHeldRoot borrows source, duplicating it with CLOEXEC before independently
// inspecting expected's physical path and ancestor chain. The caller may close
// source after return. RootRef uses capture's dev:ino identity, not mount identity;
// callers needing mount fences must maintain those separately.
func OpenHeldRoot(ctx context.Context, source *os.File, expected RootRef) (held *HeldRoot, err error) {
	if ctx == nil || source == nil || !validRootPath(expected.Path) || !identityShape.MatchString(expected.Identity) {
		return nil, ErrSelection
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	conn, err := source.SyscallConn()
	if err != nil {
		return nil, ErrIO
	}
	fd := -1
	var dupErr error
	controlErr := conn.Control(func(original uintptr) {
		fd, dupErr = unix.FcntlInt(original, unix.F_DUPFD_CLOEXEC, 0)
	})
	if fd < 0 {
		return nil, ErrIO
	}
	duplicate := os.NewFile(uintptr(fd), "held-source-root")
	keep := false
	defer func() {
		if !keep {
			if closeErr := duplicate.Close(); closeErr != nil {
				held, err = nil, ErrIO
			}
		}
	}()
	if controlErr != nil || dupErr != nil {
		return nil, ErrIO
	}
	state, err := stat(duplicate)
	if err != nil {
		return nil, err
	}
	if !directory(state).owned() {
		return nil, ErrUnsafe
	}
	inspected, err := observeOpenRoot(ctx, expected.Path)
	if err != nil {
		return nil, err
	}
	// Close the independent inspection before transferring duplicate ownership.
	current, statErr := stat(inspected.file)
	closeErr := inspected.file.Close()
	if closeErr != nil {
		return nil, ErrIO
	}
	if statErr != nil {
		return nil, statErr
	}
	if state != current || inspected.identity() != expected.Identity {
		return nil, ErrChanged
	}
	root := &sourceRoot{file: duplicate, path: expected.Path, chain: inspected.chain, state: directory(state), strict: true}
	if err := root.verify(ctx); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	keep = true
	return &HeldRoot{root: root, ref: expected}, nil
}

// Ref returns the immutable planning reference, including after Close.
func (h *HeldRoot) Ref() RootRef {
	if h == nil {
		return RootRef{}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.ref
}

// ObserveAffected uses the existing two-pass observation engine, anchored to the
// held descriptor. All paths and exclusions require fresh exact local approval.
func (h *HeldRoot) ObserveAffected(ctx context.Context, selected Selection, approval Approval) ([]handoff.Observation, error) {
	if h == nil {
		return nil, ErrState
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.validate(ctx, selected, approval); err != nil {
		return nil, err
	}
	return observeUsingRoot(ctx, selected, approval, captureSettings{
		fileBytes: handoff.MaxFileBytes, totalBytes: handoff.MaxTotalBytes,
	}, h.root)
}

// StreamFile streams only expected's exact approved path and checks its complete
// inventory record against the bytes read. Other approved paths may be absent.
// Partial output is possible on any failure: the caller must gate any success
// footer and owned publication on success of the entire transfer, not this write.
func (h *HeldRoot) StreamFile(ctx context.Context, selected Selection, approval Approval, expected handoff.File, out io.Writer) error {
	if h == nil {
		return ErrState
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.validate(ctx, selected, approval); err != nil {
		return err
	}
	if out == nil {
		return ErrSelection
	}
	if err := handoff.ValidateInventory([]handoff.File{expected}); err != nil {
		return err
	}
	allowed := false
	for _, path := range selected.Paths {
		if path == expected.Path {
			allowed = true
			break
		}
	}
	if !allowed {
		return handoff.ErrPolicyRefused
	}
	actual, declared := int64(0), int64(0)
	record, err := h.root.readTo(ctx, expected.Path, 1, make([]byte, 64<<10), &actual, &declared,
		captureSettings{fileBytes: handoff.MaxFileBytes, totalBytes: handoff.MaxTotalBytes}, out)
	if err != nil {
		return err
	}
	if record.file != expected {
		return ErrChanged
	}
	return ctx.Err()
}

func (h *HeldRoot) validate(ctx context.Context, selected Selection, approval Approval) error {
	if h.root == nil {
		return ErrState
	}
	if ctx == nil {
		return ErrSelection
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := validateSelection(selected, approval); err != nil {
		return err
	}
	if selected.Root != h.ref {
		return ErrChanged
	}
	return nil
}

// Close is idempotent, returning the original close result on subsequent calls.
// The descriptor is never retried after a close error, and source is never closed.
func (h *HeldRoot) Close() error {
	if h == nil {
		return ErrState
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.ref == (RootRef{}) {
		return ErrState
	}
	if h.root != nil {
		root := h.root
		h.root = nil
		if err := root.file.Close(); err != nil {
			h.closeErr = ErrIO
		}
	}
	return h.closeErr
}
