package remotecollect

import (
	"context"
	"errors"
	"io"
	"reflect"
	"runtime"
	"sort"
	"sync"
	"time"

	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/capture"
	"yggdrasil/internal/handoff/destination"
	"yggdrasil/internal/handoff/transfer"
)

const MaxDuration = 15 * time.Minute

type heldView interface {
	Ref() capture.RootRef
	ObserveAffected(context.Context, capture.Selection, capture.Approval) ([]handoff.Observation, error)
	StreamFile(context.Context, capture.Selection, capture.Approval, handoff.File, io.Writer) error
	Close() error
}

type publishedView interface {
	Verify(context.Context) error
	OpenCapture(context.Context) (heldView, error)
	Close() error
}

type nativePublished struct {
	*destination.PublishedWorkspace
}

func (w nativePublished) OpenCapture(ctx context.Context) (heldView, error) {
	h, err := w.PublishedWorkspace.OpenCapture(ctx)
	if err != nil {
		return nil, err
	}
	return h, nil
}

// Private per-call seams are code-only. No runtime backend, grant or checkpoint
// can be selected by an intent, environment variable or received header.
type producerDeps struct {
	inspect    func(context.Context, string) (*destination.Inspection, error)
	open       func(context.Context, *destination.Inspection, handoff.Export, destination.WorkspaceReceipt) (publishedView, error)
	checkpoint func(string) error
}

// Produce never writes source, staging or namespace data and retains no payload.
// Only Linux amd64/arm64 is enabled. The caller MUST provide context-interruptible
// output (or otherwise arrange to unblock it). Contexts cannot hard-interrupt an
// arbitrary writer or kernel syscall; cleanup joins workers rather than detaching.
func Produce(ctx context.Context, request Request, out io.Writer) error {
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64" {
		return ErrUnsupported
	}
	return produce(ctx, request, out, producerDeps{
		inspect: destination.InspectRoot,
		open: func(ctx context.Context, i *destination.Inspection, b handoff.Export, r destination.WorkspaceReceipt) (publishedView, error) {
			w, err := destination.OpenPublished(ctx, i, b, r)
			if err != nil {
				return nil, err
			}
			return nativePublished{w}, nil
		},
	})
}

func produce(ctx context.Context, request Request, out io.Writer, deps producerDeps) (err error) {
	if ctx == nil || out == nil {
		return ErrRequest
	}
	ctx, cancel := context.WithTimeout(ctx, MaxDuration)
	defer cancel()
	// All explicit flags, bounds and baseline coverage precede root inspection.
	if err := request.Validate(); err != nil {
		return err
	}
	r := cloneRequest(request)
	if ctx.Err() != nil {
		return ErrIO
	}
	i, openErr := deps.inspect(ctx, r.Root.Path)
	if openErr != nil {
		if i != nil && i.Close() != nil {
			return errors.Join(ErrChanged, ErrIO)
		}
		return ErrChanged
	}
	if i == nil {
		return ErrChanged
	}
	if i.Ref() != r.Root {
		if i.Close() != nil {
			return errors.Join(ErrChanged, ErrIO)
		}
		return ErrChanged
	}
	w, openErr := deps.open(ctx, i, r.Baseline, r.Receipt) // consumes i on every attempt
	if openErr != nil || w == nil {
		if w != nil && w.Close() != nil {
			return errors.Join(ErrChanged, ErrIO)
		}
		return ErrChanged
	}
	var h heldView
	closeOwned := func() error {
		var e error
		if h != nil {
			if h.Close() != nil {
				e = ErrIO
			}
			h = nil
		}
		if w != nil {
			if w.Close() != nil {
				e = ErrIO
			}
			w = nil
		}
		return e
	}
	defer func() { err = errors.Join(err, closeOwned()) }()
	h, openErr = w.OpenCapture(ctx)
	if openErr != nil || h == nil {
		return ErrChanged
	}
	selected := capture.Selection{Root: h.Ref(), Paths: append([]string{}, r.CurrentApproval.Paths...), Excluded: append([]string{}, r.Excluded...)}
	grant := capture.Approval{Approved: true, Root: selected.Root, PolicyDigest: r.CurrentApproval.Digest,
		Paths: append([]string{}, selected.Paths...), Excluded: append([]string{}, selected.Excluded...)}
	check := func(point string) error {
		if ctx.Err() != nil {
			return ErrIO
		}
		if deps.checkpoint != nil && deps.checkpoint(point) != nil {
			return ErrChanged
		}
		return nil
	}
	initial, observeErr := h.ObserveAffected(ctx, selected, grant)
	if observeErr != nil {
		return ErrChanged
	}
	c, collectionErr := collectionFrom(r, initial)
	if collectionErr != nil {
		return collectionErr
	}
	if err := check("observed"); err != nil {
		return err
	}
	m, returnedErr := handoff.ReturnedExport(r.Baseline, c, r.CurrentApproval)
	if returnedErr != nil {
		return ErrChanged
	}
	if err := writeHeader(ctx, out, makeHeader(r, c, m)); err != nil {
		return err
	}
	encodeErr := transfer.EncodeChecked(ctx, out, m, func(f handoff.File) (io.ReadCloser, error) {
		if err := check("before_file:" + f.Path); err != nil {
			return nil, err
		}
		if w.Verify(ctx) != nil {
			return nil, ErrChanged
		}
		return newStreamReader(ctx, func(child context.Context, out io.Writer) error {
			if h.StreamFile(child, selected, grant, f, out) != nil {
				return ErrChanged
			}
			return check("streamed:" + f.Path)
		}), nil
	}, func() error {
		if err := check("final"); err != nil {
			return err
		}
		// Retain absence proof for EVERY approved path, not merely returned files.
		last, e := h.ObserveAffected(ctx, selected, grant)
		if e != nil || !reflect.DeepEqual(initial, last) {
			return ErrChanged
		}
		if r.Validate() != nil || !grant.Approved || grant.Root != selected.Root || grant.PolicyDigest != r.CurrentApproval.Digest || !reflect.DeepEqual(grant.Paths, r.CurrentApproval.Paths) || !reflect.DeepEqual(selected.Paths, r.CurrentApproval.Paths) || !reflect.DeepEqual(grant.Excluded, r.Excluded) || !reflect.DeepEqual(selected.Excluded, r.Excluded) {
			return ErrApproval
		}
		if w.Verify(ctx) != nil {
			return ErrChanged
		}
		if err := closeOwned(); err != nil {
			return err
		}
		return nil
	})
	if encodeErr != nil {
		if errors.Is(encodeErr, ErrChanged) {
			return ErrChanged
		}
		if errors.Is(encodeErr, ErrApproval) {
			return ErrApproval
		}
		return ErrIO
	}
	return nil
}

func collectionFrom(r Request, observed []handoff.Observation) (handoff.Collection, error) {
	if observed == nil || len(observed) != len(r.CurrentApproval.Paths) {
		return handoff.Collection{}, ErrChanged
	}
	c := unchanged(r.Baseline, r.CaptureID)
	c.Files = []handoff.File{}
	for i, o := range observed {
		if o.Path != r.CurrentApproval.Paths[i] {
			return handoff.Collection{}, ErrChanged
		}
		switch o.State {
		case handoff.Present:
			if o.File == nil || o.File.Path != o.Path {
				return handoff.Collection{}, ErrChanged
			}
			c.Files = append(c.Files, *o.File)
		case handoff.Absent:
			if o.File != nil {
				return handoff.Collection{}, ErrChanged
			}
		default:
			return handoff.Collection{}, ErrChanged
		}
	}
	old := make(map[string]handoff.File, len(r.Baseline.Files))
	current := make(map[string]handoff.File, len(c.Files))
	for _, f := range r.Baseline.Files {
		old[f.Path] = f
	}
	for _, f := range c.Files {
		current[f.Path] = f
	}
	for _, f := range c.Files {
		before, had := old[f.Path]
		if !had {
			c.Changes = append(c.Changes, handoff.Change{Path: f.Path, Action: handoff.Add})
		} else if before != f {
			c.Changes = append(c.Changes, handoff.Change{Path: f.Path, Action: handoff.Modify})
		}
	}
	for _, f := range r.Baseline.Files {
		if _, has := current[f.Path]; !has {
			c.Changes = append(c.Changes, handoff.Change{Path: f.Path, Action: handoff.Delete})
		}
	}
	sort.Slice(c.Changes, func(i, j int) bool { return c.Changes[i].Path < c.Changes[j].Path })
	if c.ValidateAgainst(r.Baseline, r.CurrentApproval) != nil {
		return handoff.Collection{}, ErrChanged
	}
	return c, nil
}

// Pipe EOF is published only after StreamFile's hash/state/close checks succeed.
// Close cancels, unblocks pipe writes, and joins, even on output failure. The pipe
// has no unbounded byte buffer and no worker survives its owner returning.
type streamReader struct {
	reader *io.PipeReader
	cancel context.CancelFunc
	done   chan error
	once   sync.Once
	err    error
}

func newStreamReader(ctx context.Context, stream func(context.Context, io.Writer) error) *streamReader {
	child, cancel := context.WithCancel(ctx)
	r, w := io.Pipe()
	s := &streamReader{reader: r, cancel: cancel, done: make(chan error, 1)}
	go func() {
		err := stream(child, w)
		_ = w.CloseWithError(err)
		s.done <- err
	}()
	return s
}

func (s *streamReader) Read(p []byte) (int, error) { return s.reader.Read(p) }
func (s *streamReader) Close() error {
	s.once.Do(func() {
		s.cancel()
		_ = s.reader.Close()
		if <-s.done != nil {
			s.err = ErrIO
		}
	})
	return s.err
}
