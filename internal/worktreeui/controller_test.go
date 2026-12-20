package worktreeui

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"yggdrasil/internal/worktree"
)

type backendFunc func(context.Context, worktree.Request) worktree.Response

func (f backendFunc) Handle(ctx context.Context, r worktree.Request) worktree.Response {
	return f(ctx, r)
}

type fakeDriver struct {
	inputs     chan Input
	wake       chan struct{}
	finalized  chan struct{}
	draw       func(Model) error
	pollError  error
	pollFailed chan<- struct{}
	initError  error
	mu         sync.Mutex
	finished   bool
	lateWake   bool
}

func newFakeDriver() *fakeDriver {
	return &fakeDriver{inputs: make(chan Input, 8), wake: make(chan struct{}, 1), finalized: make(chan struct{})}
}
func (d *fakeDriver) Init() error { return d.initError }
func (d *fakeDriver) Draw(m Model) error {
	if d.draw != nil {
		return d.draw(m)
	}
	return nil
}
func (d *fakeDriver) Poll() (Input, error) {
	if d.pollError != nil {
		if d.pollFailed != nil {
			d.pollFailed <- struct{}{}
		}
		return Input{}, d.pollError
	}
	select {
	case in := <-d.inputs:
		return in, nil
	case <-d.wake:
		return Input{}, nil
	}
}
func (d *fakeDriver) Wake() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.finished {
		d.lateWake = true
	}
	select {
	case d.wake <- struct{}{}:
	default:
	}
}
func (d *fakeDriver) Fini() {
	d.mu.Lock()
	d.finished = true
	d.mu.Unlock()
	close(d.finalized)
}

func waitTest[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for owned controller work")
		var zero T
		return zero
	}
}

func cleanupController(t *testing.T, d *fakeDriver, cancel context.CancelFunc, release chan struct{}) func() {
	t.Helper()
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	t.Cleanup(func() {
		cancel()
		unblock()
		select {
		case <-d.finalized:
		case <-time.After(30 * time.Second):
			t.Error("controller cleanup could not join owned work")
		}
	})
	return unblock
}

func TestControllerCloseAndTerminalFailureJoinAdmittedWork(t *testing.T) {
	for _, mode := range []string{"close", "draw_failure", "poll_failure"} {
		t.Run(mode, func(t *testing.T) {
			d := newFakeDriver()
			entered := make(chan context.Context, 1)
			release := make(chan struct{})
			ctx, cancel := context.WithCancel(context.Background())
			unblock := cleanupController(t, d, cancel, release)
			backendExited := make(chan struct{})
			backendError := make(chan error, 1)
			backend := backendFunc(func(ctx context.Context, _ worktree.Request) worktree.Response {
				entered <- ctx
				<-release
				backendError <- ctx.Err()
				close(backendExited)
				return worktree.Response{Disposition: "succeeded"}
			})
			failure := errors.New("terminal failed")
			failureObserved := make(chan struct{}, 1)
			closingObserved := make(chan struct{}, 1)
			d.draw = func(m Model) error {
				if m.Closing {
					select {
					case closingObserved <- struct{}{}:
					default:
					}
				}
				if mode == "draw_failure" {
					failureObserved <- struct{}{}
					return failure
				}
				if mode == "close" && m.Closing {
					unblock()
				}
				return nil
			}
			if mode == "poll_failure" {
				d.pollError = failure
				d.pollFailed = failureObserved
			}
			done := make(chan error, 1)
			go func() { _, err := Run(ctx, d, backend, Options{}); done <- err }()
			waitTest(t, entered)
			if mode == "close" {
				d.inputs <- Input{Kind: Close}
				waitTest(t, closingObserved)
			} else {
				waitTest(t, failureObserved)
				unblock()
			}
			if err := waitTest(t, done); (mode == "close" && err != nil) || (mode != "close" && !errors.Is(err, failure)) {
				t.Fatal("wrong exit error", err)
			}
			waitTest(t, backendExited)
			waitTest(t, d.finalized)
			if err := waitTest(t, backendError); err != nil {
				t.Fatal("normal close/failure cancelled admitted context", err)
			}
			d.mu.Lock()
			late := d.lateWake
			d.mu.Unlock()
			if late {
				t.Fatal("worker woke finalized driver")
			}
		})
	}
}

func TestControllerCancellationSignalsThenJoins(t *testing.T) {
	for _, mode := range []string{"context", "interrupt"} {
		t.Run(mode, func(t *testing.T) {
			d := newFakeDriver()
			entered := make(chan struct{})
			cancelObserved := make(chan struct{})
			release := make(chan struct{})
			backend := backendFunc(func(ctx context.Context, _ worktree.Request) worktree.Response {
				close(entered)
				<-ctx.Done()
				close(cancelObserved)
				<-release // Cancellation alone must not let Run return.
				return worktree.Response{Disposition: "cancelled"}
			})
			ctx, cancel := context.WithCancel(context.Background())
			unblock := cleanupController(t, d, cancel, release)
			done := make(chan error, 1)
			go func() { _, err := Run(ctx, d, backend, Options{}); done <- err }()
			waitTest(t, entered)
			if mode == "context" {
				cancel()
			} else {
				d.inputs <- Input{Kind: Interrupt}
			}
			waitTest(t, cancelObserved)
			select {
			case <-d.finalized:
				t.Fatal("Fini ran before worker joined")
			default:
			}
			select {
			case <-done:
				t.Fatal("Run returned while Handle continued")
			default:
			}
			unblock()
			err := waitTest(t, done)
			if !errors.Is(err, context.Canceled) {
				t.Fatal("parent or semantic cancellation error lost", err)
			}
			waitTest(t, d.finalized)
		})
	}
}

func TestWorkerBoundedMailboxWakeAndSequentialOwnership(t *testing.T) {
	d := newFakeDriver()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	jobs := make(chan Effect, 1)
	results := make(chan Completion, 1)
	done := make(chan struct{})
	var closeJobs sync.Once
	t.Cleanup(func() {
		closeJobs.Do(func() { close(jobs) })
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Error("worker cleanup did not join")
		}
	})
	backend := backendFunc(func(_ context.Context, r worktree.Request) worktree.Response {
		id := r.OperationID
		return worktree.Response{RequestID: r.RequestID, OperationID: &id}
	})
	// A full wake mailbox must not block worker shutdown/publication.
	d.Wake()
	go worker(ctx, backend, d, jobs, results, done)
	jobs <- Effect{Kind: LoadCapabilities, CallID: 7}
	c := waitTest(t, results)
	if c.Effect.CallID != 7 || c.Err != nil || c.Response.RequestID == "" {
		t.Fatal("completion correlation lost")
	}
	jobs <- Effect{Kind: PreviewCreate, CallID: 8, SourceDir: "/repo", Create: worktree.CreateParams{BranchMode: "new"}}
	c = waitTest(t, results)
	if c.Err != nil || c.Effect.OperationID == "" || c.Response.OperationID == nil || *c.Response.OperationID != c.Effect.OperationID {
		t.Fatal("worker did not retain the generated preview operation UUID")
	}
	knownID := "12345678-1234-4234-8234-123456789abc"
	jobs <- Effect{Kind: PreviewCreate, CallID: 9, SourceDir: "/repo", OperationID: knownID, Create: worktree.CreateParams{BranchMode: "new"}}
	c = waitTest(t, results)
	if c.Err != nil || c.Effect.OperationID != knownID || c.Response.OperationID == nil || *c.Response.OperationID != knownID {
		t.Fatal("preparation replaced a known preview operation UUID")
	}
	closeJobs.Do(func() { close(jobs) })
	waitTest(t, done)
	d.Fini()
	if cap(jobs) != 1 || cap(results) != 1 {
		t.Fatal("unbounded worker mailbox")
	}
}

func TestAlreadyCancelledControllerAdmitsNoBackendWork(t *testing.T) {
	d := newFakeDriver()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	called := false
	backend := backendFunc(func(context.Context, worktree.Request) worktree.Response {
		called = true
		return worktree.Response{}
	})
	_, err := Run(ctx, d, backend, Options{})
	if !errors.Is(err, context.Canceled) || called {
		t.Fatal("cancelled controller admitted new work", err)
	}
	waitTest(t, d.finalized)
}
