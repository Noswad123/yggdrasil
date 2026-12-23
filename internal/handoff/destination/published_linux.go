//go:build linux && (amd64 || arm64)

package destination

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strconv"

	"golang.org/x/sys/unix"
	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/capture"
	"yggdrasil/internal/handoff/transfer"
	"yggdrasil/internal/strictjson"
)

const publishedRecordBytes = 64 << 10

type publishedControl struct {
	file    *os.File // O_PATH, never a writable or caller-visible handle
	state   stageState
	content handoff.File
}

type publishedVerification struct {
	Contract     string            `json:"contract"`
	Disposition  string            `json:"disposition"`
	Verification transfer.Verified `json:"verification"`
}

// PublishedWorkspace holds exact read-only destination bindings, not a frozen
// source tree. Ordinary edits, additions and deletions below source are allowed.
// It exposes neither an os.File nor an alternate pathname capture interface.
// All methods are nonconcurrent; Close permanently consumes the view.
type PublishedWorkspace struct {
	root, ns, source, proc *os.File
	ref                    RootRef
	chain                  []rootSignature
	name                   string
	nsState, sourceState   stageState
	controls               map[string]publishedControl
	// Private per-call fault/race seams; public entry points always use native IO.
	ops        stageIO
	checkpoint func(string) error
}

func openPublishedPlatform(ctx context.Context, i *Inspection, baseline handoff.Export, expected WorkspaceReceipt) (*PublishedWorkspace, error) {
	return openPublished(ctx, i, baseline, expected, nativeStageIO(), nil)
}

func openPublished(ctx context.Context, i *Inspection, baseline handoff.Export, expected WorkspaceReceipt, ops stageIO, checkpoint func(string) error) (result *PublishedWorkspace, err error) {
	if i == nil || i.file == nil {
		return nil, ErrUnsafe
	}
	w := &PublishedWorkspace{root: i.file, ref: i.ref, chain: append([]rootSignature(nil), i.chain...), controls: map[string]publishedControl{}, ops: ops, checkpoint: checkpoint}
	i.file = nil
	defer func() {
		if err != nil {
			err = errors.Join(err, w.release())
			result = nil
		}
	}()
	if ctx == nil {
		return nil, ErrUnsafe
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := ValidateWorkspaceReceipt(baseline, expected); err != nil {
		return nil, err
	}
	if err := revalidate(ctx, w.root, w.ref, w.chain); err != nil {
		return nil, err
	}
	w.name = "workspace-" + baseline.WorkspaceID
	identity := w.chain[len(w.chain)-1]
	openDir := func(parent *os.File, name string) (*os.File, stageState, error) {
		meta, state, err := stageObjectAt(parent, name)
		if err != nil {
			return nil, stageState{}, err
		}
		if err := ops.close(meta); err != nil {
			return nil, stageState{}, ErrIO
		}
		if !validStageState(state, identity, true, 0700) {
			return nil, stageState{}, ErrUnsafe
		}
		file, err := stageOpenDir(parent, name, state, identity)
		return file, state, err
	}
	w.ns, w.nsState, err = openDir(w.root, w.name)
	if err != nil {
		return nil, err
	}
	w.source, w.sourceState, err = openDir(w.ns, "source")
	if err != nil {
		return nil, err
	}
	if err := w.members(); err != nil {
		return nil, err
	}
	w.proc, err = openStageProc()
	if err != nil {
		return nil, err
	}
	intent := stageIntent{"ygg.handoff.destination-intent.v1", baseline.OperationID, baseline.WorkspaceID, baseline.Incarnation, expected.ManifestDigest, baseline.PolicyDigest, PolicyDigest(), StagingPolicyDigest()}
	verified := publishedVerification{"ygg.handoff.tree-verified.v1", "tree_verified", transfer.Verified{
		Contract: transfer.VerificationContract, Version: transfer.Version, Disposition: "stream_verified",
		OperationID: expected.OperationID, WorkspaceID: expected.WorkspaceID, Incarnation: expected.Incarnation,
		PolicyDigest: expected.PolicyDigest, ManifestDigest: expected.ManifestDigest, Files: expected.Files, Bytes: expected.Bytes,
	}}
	for _, record := range []struct {
		name     string
		expected any
	}{
		{"intent.json", intent}, {"manifest.json", baseline}, {"verified.json", verified}, {"ready.json", expected},
	} {
		data, err := w.readControl(ctx, record.name)
		if err != nil {
			return nil, err
		}
		if record.name == "manifest.json" {
			decoded, err := handoff.DecodeExport(data)
			if err != nil || !reflect.DeepEqual(decoded, baseline) {
				return nil, ErrManifest
			}
		} else if err := publishedExactJSON(data, record.expected); err != nil {
			return nil, err
		}
	}
	if err := w.Verify(ctx); err != nil {
		return nil, err
	}
	return w, nil
}

// Strict decode rejects aliases, duplicates, nulls and lossy Unicode; comparing
// complete JSON values also rejects omitted zero-valued required fields.
func publishedExactJSON(data []byte, expected any) error {
	decoded := reflect.New(reflect.TypeOf(expected)).Interface()
	if strictjson.Decode(data, decoded) != nil || !reflect.DeepEqual(reflect.ValueOf(decoded).Elem().Interface(), expected) {
		return ErrManifest
	}
	encoded, err := json.Marshal(expected)
	if err != nil {
		return ErrManifest
	}
	decode := func(b []byte) (any, error) {
		var v any
		d := json.NewDecoder(bytes.NewReader(b))
		d.UseNumber()
		err := d.Decode(&v)
		return v, err
	}
	got, err := decode(data)
	want, wantErr := decode(encoded)
	if err != nil || wantErr != nil || !reflect.DeepEqual(got, want) {
		return ErrManifest
	}
	return nil
}

func (w *PublishedWorkspace) members() error {
	return stageMembers(w.ns, map[string]bool{"intent.json": true, "manifest.json": true, "verified.json": true, "ready.json": true, "source": true}, w.ops)
}

func (w *PublishedWorkspace) check(ctx context.Context, point string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if w.checkpoint != nil {
		if err := w.checkpoint(point); err != nil {
			return err
		}
	}
	return ctx.Err()
}

func (w *PublishedWorkspace) readControl(ctx context.Context, name string) (data []byte, err error) {
	meta, before, err := stageObjectAt(w.ns, name)
	if err != nil {
		return nil, err
	}
	retained := false
	defer func() {
		if !retained {
			if closeErr := w.ops.close(meta); closeErr != nil {
				err = errors.Join(err, ErrIO)
			}
		}
	}()
	limit := int64(publishedRecordBytes)
	if name == "manifest.json" {
		limit = handoff.MaxManifestBytes
	}
	if !validStageState(before, w.chain[len(w.chain)-1], false, 0600) {
		return nil, ErrUnsafe
	}
	if before.size > limit {
		return nil, ErrLimit
	}
	if err := w.check(ctx, "control_pinned:"+name); err != nil {
		return nil, err
	}
	fd, openErr := unix.Openat(int(w.proc.Fd()), strconv.FormatUint(uint64(meta.Fd()), 10), unix.O_RDONLY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if openErr != nil {
		return nil, ErrIO
	}
	file := os.NewFile(uintptr(fd), "published-control-read")
	defer func() {
		if closeErr := w.ops.close(file); closeErr != nil {
			err = errors.Join(err, ErrIO)
		}
	}()
	opened, err := stageStateOf(file)
	if err != nil || opened != before {
		return nil, errors.Join(ErrChanged, err)
	}
	data = make([]byte, int(before.size))
	for offset := 0; offset < len(data); {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		end := offset + transfer.BufferBytes
		if end > len(data) {
			end = len(data)
		}
		n, readErr := file.Read(data[offset:end])
		offset += n
		if readErr != nil || n == 0 {
			return nil, ErrIO
		}
	}
	var extra [1]byte
	if n, readErr := file.Read(extra[:]); n != 0 || readErr != io.EOF {
		return nil, ErrChanged
	}
	after, err := stageStateOf(file)
	if err != nil || after != before {
		return nil, errors.Join(ErrChanged, err)
	}
	sum := sha256.Sum256(data)
	content := handoff.File{Path: name, Size: before.size, SHA256: hex.EncodeToString(sum[:]), Mode: handoff.Regular}
	if err := verifyStageRegular(ctx, w.ns, name, before, content, w.chain[len(w.chain)-1], w.proc, w.ops, make([]byte, transfer.BufferBytes), true); err != nil {
		return nil, err
	}
	w.controls[name] = publishedControl{meta, before, content}
	retained = true
	return data, nil
}

// Verify rechecks the named root chain, namespace/source directory identities,
// exact namespace members and pinned control metadata/content. It never inventories
// source or opens source file bytes. Directory content timestamps/link counts are
// deliberately not identities, so normal source work does not invalidate the view.
func (w *PublishedWorkspace) Verify(ctx context.Context) error {
	if w == nil || w.root == nil || w.ns == nil || w.source == nil || w.proc == nil || ctx == nil || len(w.controls) != 4 {
		return ErrUnsafe
	}
	if err := w.check(ctx, "before_verify"); err != nil {
		return err
	}
	if err := w.bindings(ctx); err != nil {
		return err
	}
	buffer := make([]byte, transfer.BufferBytes)
	controls := func(content bool) error {
		for _, name := range []string{"intent.json", "manifest.json", "verified.json", "ready.json"} {
			record := w.controls[name]
			current, err := stageStateOf(record.file)
			if err != nil || current != record.state {
				return errors.Join(ErrChanged, err)
			}
			if err := verifyStageRegular(ctx, w.ns, name, record.state, record.content, w.chain[len(w.chain)-1], w.proc, w.ops, buffer, content); err != nil {
				return err
			}
		}
		return ctx.Err()
	}
	if err := controls(true); err != nil {
		return err
	}
	if err := w.check(ctx, "controls_verified"); err != nil {
		return err
	}
	if err := w.bindings(ctx); err != nil {
		return err
	}
	// Finish with another pinned/named metadata sweep, so earlier controls cannot
	// change unnoticed while later controls or directory bindings are sampled.
	return controls(false)
}

func (w *PublishedWorkspace) bindings(ctx context.Context) error {
	if err := revalidate(ctx, w.root, w.ref, w.chain); err != nil {
		return err
	}
	for _, dir := range []struct {
		file  *os.File
		state stageState
	}{{w.ns, w.nsState}, {w.source, w.sourceState}} {
		current, err := stageStateOf(dir.file)
		if err != nil || current.sig != dir.state.sig || !validStageState(current, w.chain[len(w.chain)-1], true, 0700) {
			return errors.Join(ErrChanged, err)
		}
	}
	if err := verifyStageBindings(w.root, w.ns, w.name, w.nsState, w.sourceState, w.chain[len(w.chain)-1], w.ops); err != nil {
		return err
	}
	if err := w.members(); err != nil {
		return err
	}
	return ctx.Err()
}

// OpenCapture lends the retained source descriptor to capture, which duplicates
// an owned anchor. Closing either owner cannot close the other's descriptor.
// The returned view still requires explicit caller-approved selection/policy.
func (w *PublishedWorkspace) OpenCapture(ctx context.Context) (held *capture.HeldRoot, err error) {
	if err := w.Verify(ctx); err != nil {
		return nil, err
	}
	// Capture's reference uses dev:ino; destination separately fences mount IDs
	// and the complete named chain before and after duplicating the held source.
	ref := capture.RootRef{Path: filepath.Join(w.ref.Path, w.name, "source"), Identity: fmt.Sprintf("%x:%x", w.sourceState.sig.dev, w.sourceState.sig.ino)}
	held, err = capture.OpenHeldRoot(ctx, w.source, ref)
	if err != nil {
		return nil, err
	}
	if err := w.Verify(ctx); err != nil {
		return nil, errors.Join(err, held.Close())
	}
	return held, nil
}

// Close verifies before releasing all owned descriptors, even on verification or
// close failure. Descriptors are never retried. A closed view cannot be reused.
func (w *PublishedWorkspace) Close() error {
	if w == nil || w.root == nil {
		return nil
	}
	err := w.Verify(context.Background())
	return errors.Join(err, w.release())
}

func (w *PublishedWorkspace) release() (err error) {
	for name, record := range w.controls {
		delete(w.controls, name)
		if record.file != nil && w.ops.close(record.file) != nil {
			err = errors.Join(err, ErrIO)
		}
	}
	for _, slot := range []**os.File{&w.proc, &w.source, &w.ns, &w.root} {
		file := *slot
		*slot = nil
		if file != nil && w.ops.close(file) != nil {
			err = errors.Join(err, ErrIO)
		}
	}
	return err
}
