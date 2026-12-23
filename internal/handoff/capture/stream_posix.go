//go:build linux || darwin

package capture

import (
	"context"
	"io"

	"yggdrasil/internal/handoff"
)

// StreamFile sends one explicitly approved file to a trusted caller-owned writer,
// using the same validated descriptors/metadata as Capture. The writer may receive
// partial bytes before an error; only an owned unpublished staging sink is suitable.
// This is not an atomic payload or approval grant. The caller must not expose or
// publish bytes until the returned metadata/hash, all files and durable store agree.
func StreamFile(ctx context.Context, selected Selection, approval Approval, expected handoff.File, sink io.Writer) (err error) {
	if ctx == nil || sink == nil {
		return ErrSelection
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := validateSelection(selected, approval); err != nil {
		return err
	}
	if !platformQualified {
		return ErrUnsupported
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
	root, err := openRoot(ctx, selected.Root.Path)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := root.file.Close(); closeErr != nil && err == nil {
			err = ErrIO
		}
	}()
	if root.identity() != selected.Root.Identity {
		return ErrChanged
	}
	actual, declared := int64(0), int64(0)
	record, err := root.readTo(ctx, expected.Path, 1, make([]byte, 64<<10), &actual, &declared,
		captureSettings{fileBytes: handoff.MaxFileBytes, totalBytes: handoff.MaxTotalBytes}, sink)
	if err != nil {
		return err
	}
	if record.file != expected {
		return ErrChanged
	}
	return nil
}
