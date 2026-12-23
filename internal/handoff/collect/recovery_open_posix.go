//go:build linux || darwin

package collect

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"

	"golang.org/x/sys/unix"
	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/start"
)

type recoveryOpenDeps struct {
	openReady func(context.Context, start.Profile, string, start.LocalResult, bool) (*start.ReadyInspection, error)
	ops       recoveryIO
}

type recoveryRootBinding struct {
	path   string
	state  recoveryState
	absent bool
}
type recoveryOpened struct {
	s                *recoveryStore
	namespace, files *os.File
	controls, blobs  []recoveryLeaf
	roots            []recoveryRootBinding
	physical         []string
	verifyReady      func(context.Context) error
}

// OpenRecovery reopens only caller-acknowledged, previously verified evidence.
// ackRecovery asserts original recovery completion was successfully observed,
// not that Collect exited zero (conflict/unknown reviews legitimately exit one).
// Neither ready.json nor a decodable envelope supplies either acknowledgment.
func OpenRecovery(ctx context.Context, in ApplyInputs, ackLocal, ackRecovery bool) (*RecoveryInspection, error) {
	return openRecovery(ctx, in, ackLocal, ackRecovery, recoveryOpenDeps{start.OpenLocalReady, recoveryDefaultIO()})
}

func openRecovery(ctx context.Context, in ApplyInputs, ackLocal, ackRecovery bool, deps recoveryOpenDeps) (inspection *RecoveryInspection, err error) {
	if !ackLocal || !ackRecovery {
		return nil, ErrApplyApproval
	}
	if ctx == nil {
		return nil, ErrRequest
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := ValidateApplyInputs(in); err != nil {
		return nil, err
	}
	if deps.openReady == nil || deps.ops.read == nil || deps.ops.close == nil || deps.ops.privacy == nil {
		return nil, ErrRequest
	}
	// Own all metadata that will outlive this call before invoking dependencies.
	in.Profile.Policy.Paths = append([]string{}, in.Profile.Policy.Paths...)
	in.Profile.Policy.Excluded = append([]string{}, in.Profile.Policy.Excluded...)
	in.Policy.Paths = append([]string{}, in.Policy.Paths...)
	in.Policy.Excluded = append([]string{}, in.Policy.Excluded...)
	localReceipt := *in.LocalReady.PayloadReceipt
	in.LocalReady.PayloadReceipt = &localReceipt
	ack := *in.CollectResult.Recovery
	r := &RecoveryInspection{receipt: ack}
	d := &recoveryOpened{s: &recoveryStore{ctx: ctx, ops: deps.ops, owned: map[*os.File]bool{}}, physical: append(collectRoots(in.Profile), in.RecoveryRoot)}
	r.data = d
	defer func() {
		if err != nil {
			err = errors.Join(ErrRecovery, err, r.Close())
			inspection = nil
		}
	}()
	if err = collectPhysicalRoots(d.physical); err != nil {
		return nil, err
	}
	if d.roots, err = recoveryBindRoots(d.physical); err != nil {
		return nil, err
	}
	ready, e := deps.openReady(ctx, in.Profile, in.OperationID, in.LocalReady, true)
	if e != nil || ready == nil || ready.Retained == nil {
		if ready != nil && ready.Retained != nil {
			e = errors.Join(e, ready.Retained.Close())
		}
		return nil, errors.Join(ErrLocalReady, e)
	}
	r.baseline = ready.Retained.Manifest()
	r.checkout = ready.Checkout
	baseDigest, validation := r.baseline.Digest()
	if baseDigest != ack.BaselineDigest || ready.Expected.ManifestDigest != ack.BaselineDigest || ready.Expected.OperationID != in.OperationID || ready.Expected.WorkspaceID != ack.WorkspaceID || ready.Expected.Incarnation != ack.Incarnation || ready.Expected.PolicyDigest != r.baseline.PolicyDigest || r.baseline.OperationID != in.OperationID || r.baseline.WorkspaceID != ack.WorkspaceID || r.baseline.Incarnation != ack.Incarnation || r.checkout.Path != in.LocalReady.WorktreePath {
		validation = errors.Join(validation, ErrStale)
	}
	// Baseline is metadata only. Never keep its retained descriptor alive while
	// reading returned bodies, even on failed validation or close.
	closeErr := ready.Retained.Close()
	if validation != nil || closeErr != nil {
		return nil, errors.Join(ErrLocalReady, validation, closeErr)
	}
	expected := ready.Expected
	d.verifyReady = func(ctx context.Context) error {
		fresh, e := deps.openReady(ctx, in.Profile, in.OperationID, in.LocalReady, true)
		if e != nil || fresh == nil || fresh.Retained == nil {
			if fresh != nil && fresh.Retained != nil {
				e = errors.Join(e, fresh.Retained.Close())
			}
			return errors.Join(ErrLocalReady, e)
		}
		matches := fresh.Expected == expected && fresh.Checkout == r.checkout && reflect.DeepEqual(fresh.Retained.Manifest(), r.baseline)
		ce := fresh.Retained.Close()
		if !matches || ce != nil {
			return errors.Join(ErrLocalReady, ce)
		}
		return nil
	}
	if err = d.checkBindings(); err != nil {
		return nil, err
	}
	root, e := d.s.openRoot(in.RecoveryRoot)
	if e != nil {
		return nil, e
	}
	if d.namespace, err = d.s.addDir(root, "collect-"+in.CaptureID, true); err != nil {
		return nil, err
	}
	if d.files, err = d.s.addDir(d.namespace, "files", true); err != nil {
		return nil, err
	}
	if err = d.members(-1); err != nil {
		return nil, err
	}
	controlData := map[string][]byte{}
	for _, name := range []string{"baseline.json", "collection.json", "returned-manifest.json", "ready.json"} {
		limit := int64(handoff.MaxManifestBytes)
		if name == "ready.json" {
			limit = 64 << 10
		}
		leaf, e := d.leaf(d.namespace, name, limit)
		if e != nil {
			return nil, e
		}
		var buf bytes.Buffer
		if e = d.read(ctx, leaf, &buf); e != nil {
			return nil, e
		}
		controlData[name] = buf.Bytes()
		leaf.hash = recoveryControlHash(buf.Bytes())
		d.controls = append(d.controls, leaf)
	}
	storedBase, e := handoff.DecodeExport(controlData["baseline.json"])
	if e != nil || !reflect.DeepEqual(storedBase, r.baseline) {
		return nil, ErrStale
	}
	r.collection, e = handoff.DecodeCollection(controlData["collection.json"])
	if e != nil {
		return nil, e
	}
	if r.collection.CaptureID != in.CaptureID || collectDigest(r.collection) != ack.CollectionDigest {
		return nil, ErrStale
	}
	policyDigest, e := in.Policy.Digest(in.Profile)
	if e != nil {
		return nil, e
	}
	if e = r.collection.ValidateAgainst(r.baseline, handoff.Approval{Approved: true, Digest: policyDigest, Paths: in.Policy.Paths}); e != nil {
		return nil, errors.Join(ErrPolicy, e)
	}
	// The immutable returned manifest uses the HISTORICAL ingress digest in the
	// acknowledged receipt, never the current apply policy's revision/digest.
	r.manifest = handoff.Export{Contract: handoff.Contract, Version: handoff.Version, OperationID: ack.OperationID, WorkspaceID: ack.WorkspaceID, Incarnation: ack.Incarnation, PolicyDigest: ack.PolicyDigest, Files: append([]handoff.File{}, r.collection.Files...)}
	md, e := r.manifest.Digest()
	if e != nil || md != ack.ManifestDigest {
		return nil, ErrStale
	}
	storedManifest, e := handoff.DecodeExport(controlData["returned-manifest.json"])
	if e != nil || !reflect.DeepEqual(storedManifest, r.manifest) {
		return nil, ErrStale
	}
	var storedReceipt RecoveryReceipt
	if recoveryClosedDecode(controlData["ready.json"], &storedReceipt) != nil || storedReceipt != ack {
		return nil, ErrStale
	}
	var total int64
	for _, f := range r.manifest.Files {
		total += f.Size
	}
	if len(r.manifest.Files) != ack.Files || total != ack.Bytes {
		return nil, ErrStale
	}
	if err = d.members(len(r.manifest.Files)); err != nil {
		return nil, err
	}
	// No returned blob has been opened before full current-policy validation.
	for i, f := range r.manifest.Files {
		leaf, e := d.leaf(d.files, fmt.Sprintf("%06d.bin", i), handoff.MaxFileBytes)
		if e != nil || leaf.state.size != f.Size {
			return nil, ErrRecovery
		}
		leaf.hash = f.SHA256
		d.blobs = append(d.blobs, leaf)
	}
	state, e := recoveryStat(d.namespace)
	if e != nil {
		return nil, e
	}
	r.ref = RecoveryRef{Path: ack.Directory, Identity: collectDigest(struct {
		Device, Inode      uint64
		Mode, Owner, Group uint32
	}{state.dev, state.ino, state.mode, state.uid, state.gid})}
	if err = r.Verify(ctx); err != nil {
		return nil, err
	}
	return r, nil
}

// Bind existing ancestors too, including the first absent component. Missing
// original source roots are legitimate; creating or aliasing one later is drift.
func recoveryBindRoots(paths []string) ([]recoveryRootBinding, error) {
	var out []recoveryRootBinding
	seen := map[string]bool{}
	for _, path := range paths {
		var chain []string
		for p := path; p != "/"; p = filepath.Dir(p) {
			chain = append(chain, p)
		}
		for i := len(chain) - 1; i >= 0; i-- {
			p := chain[i]
			var st unix.Stat_t
			e := unix.Lstat(p, &st)
			absent := errors.Is(e, unix.ENOENT)
			if e != nil && !absent {
				return nil, ErrFile
			}
			state := recoveryNative(st)
			if !absent && state.mode&unix.S_IFMT != unix.S_IFDIR {
				return nil, ErrFile
			}
			if !seen[p] {
				out = append(out, recoveryRootBinding{p, state, absent})
				seen[p] = true
			}
			if absent {
				break
			}
		}
	}
	return out, nil
}

func (d *recoveryOpened) checkBindings() error {
	if err := collectPhysicalRoots(d.physical); err != nil {
		return err
	}
	for _, b := range d.roots {
		var st unix.Stat_t
		e := unix.Lstat(b.path, &st)
		if b.absent {
			if !errors.Is(e, unix.ENOENT) {
				return ErrStale
			}
			continue
		}
		if e != nil || !b.state.sameDir(recoveryNative(st)) {
			return ErrStale
		}
	}
	return d.s.checkDirs(false)
}

func (d *recoveryOpened) members(count int) error {
	if err := d.s.members(d.namespace, []string{"baseline.json", "collection.json", "returned-manifest.json", "ready.json", "files"}); err != nil {
		return err
	}
	if count >= 0 {
		names := make([]string, count)
		for i := range names {
			names[i] = fmt.Sprintf("%06d.bin", i)
		}
		if err := d.s.members(d.files, names); err != nil {
			return err
		}
	}
	return d.checkBindings()
}

func (d *recoveryOpened) leaf(parent *os.File, name string, limit int64) (recoveryLeaf, error) {
	st, e := recoveryNamed(parent, name)
	if e != nil || st.size < 0 || st.size > limit || !st.privateFile(st.size) {
		return recoveryLeaf{}, ErrRecovery
	}
	return recoveryLeaf{parent: parent, name: name, state: st}, nil
}

// read checks privacy and metadata before bytes and again through descriptor
// close. The Darwin metadata/read-open interval requires cooperating writers;
// Linux pins an O_PATH inode before obtaining its readable description.
func (d *recoveryOpened) read(ctx context.Context, leaf recoveryLeaf, out io.Writer) (err error) {
	if ctx == nil {
		return ErrRequest
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	if err = d.checkBindings(); err != nil {
		return err
	}
	named, e := recoveryNamed(leaf.parent, leaf.name)
	if e != nil || named != leaf.state {
		return ErrStale
	}
	f, e := d.s.openRecoveryData(leaf)
	if e != nil {
		return e
	}
	defer func() {
		held, se := recoveryStat(f)
		named, ne := recoveryNamed(leaf.parent, leaf.name)
		if se != nil || ne != nil || held != leaf.state || named != leaf.state {
			err = errors.Join(err, ErrStale)
		} else {
			err = errors.Join(err, d.s.private(f, held))
		}
		err = errors.Join(err, d.s.close(f))
		named, ne = recoveryNamed(leaf.parent, leaf.name)
		if ne != nil || named != leaf.state {
			err = errors.Join(err, ErrStale)
		}
		err = errors.Join(err, d.checkBindings(), ctx.Err())
	}()
	held, e := recoveryStat(f)
	if e != nil || held != leaf.state {
		return ErrStale
	}
	if e = d.s.private(f, held); e != nil {
		return e
	}
	h := sha256.New()
	if d.s.buffer == nil {
		d.s.buffer = make([]byte, 64<<10)
	}
	buf := d.s.buffer
	left := leaf.state.size
	for left > 0 {
		if err = ctx.Err(); err != nil {
			return err
		}
		part := buf
		if int64(len(part)) > left {
			part = part[:int(left)]
		}
		n, e := d.s.ops.read(f, part)
		if n < 0 || n > len(part) {
			return ErrRecovery
		}
		if n > 0 {
			_, _ = h.Write(part[:n])
			left -= int64(n)
			if out != nil {
				written, we := out.Write(part[:n])
				if we != nil {
					return we
				}
				if written != n {
					return io.ErrShortWrite
				}
			}
		}
		if e != nil && !(e == io.EOF && left == 0) {
			return errors.Join(ErrRecovery, e)
		}
		if n == 0 {
			return ErrRecovery
		}
	}
	var one [1]byte
	n, e := d.s.ops.read(f, one[:])
	if n != 0 || e != io.EOF {
		return ErrRecovery
	}
	if leaf.hash != "" && hex.EncodeToString(h.Sum(nil)) != leaf.hash {
		return ErrRecovery
	}
	return nil
}

// Verify revalidates every bound control and all retained body bytes, bounded by
// the validated inventory (1 GiB total), without reading source/baseline bodies.
func (r *RecoveryInspection) Verify(ctx context.Context) error {
	if r == nil {
		return ErrRecovery
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.data == nil || ctx == nil {
		return ErrRecovery
	}
	d := r.data
	d.s.ctx = ctx
	if err := d.verifyReady(ctx); err != nil {
		return err
	}
	if err := d.members(len(d.blobs)); err != nil {
		return err
	}
	for _, leaf := range append(append([]recoveryLeaf{}, d.controls...), d.blobs...) {
		if err := d.read(ctx, leaf, nil); err != nil {
			return err
		}
	}
	return errors.Join(d.members(len(d.blobs)), d.verifyReady(ctx))
}

// CopyFile may leave partial bytes in out on ANY error, including close failure.
// out must be a caller-owned unpublished sink; publish only after a nil return.
func (r *RecoveryInspection) CopyFile(ctx context.Context, expected handoff.File, out io.Writer) error {
	if r == nil {
		return ErrRecovery
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.data == nil || out == nil || ctx == nil {
		return ErrRecovery
	}
	d := r.data
	d.s.ctx = ctx
	i := -1
	for n, f := range r.manifest.Files {
		if f == expected {
			i = n
			break
		}
	}
	if i < 0 {
		return ErrRequest
	}
	if err := d.verifyReady(ctx); err != nil {
		return err
	}
	if err := d.members(len(d.blobs)); err != nil {
		return err
	}
	for _, leaf := range d.controls {
		if err := d.read(ctx, leaf, nil); err != nil {
			return err
		}
	}
	err := d.read(ctx, d.blobs[i], out)
	return errors.Join(err, d.members(len(d.blobs)), d.verifyReady(ctx))
}

// Close consumes every owned descriptor exactly once, even when an earlier close
// failed. Subsequent calls return the first result and never retry a consumed FD.
func (r *RecoveryInspection) Close() error {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return r.closeErr
	}
	r.closed = true
	if r.data == nil {
		return nil
	}
	d := r.data
	// Closing must still release handles after cancellation.
	d.s.ctx = context.Background()
	err := d.checkBindings()
	d.s.dirs = nil
	r.closeErr = errors.Join(err, d.s.closeAll())
	return r.closeErr
}

// Keep typed JSON canonical hashes for controls; body hashes come from the ACK-
// bound manifest. Exact raw hashes additionally detect semantically equal edits.
func recoveryControlHash(data []byte) string {
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:])
}
