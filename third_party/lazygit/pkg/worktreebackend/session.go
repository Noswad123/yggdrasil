package worktreebackend

import (
	"context"
	"errors"
	"time"

	"github.com/jesseduffield/lazygit/pkg/utils"
	"github.com/sasha-s/go-deadlock"
)

var (
	ErrSessionClosed   = errors.New("native worktree session is closed")
	ErrSessionBusy     = errors.New("native worktree operation is in progress")
	ErrReviewConsumed  = errors.New("native worktree review was already consumed")
	ErrSessionCapacity = errors.New("native worktree session outcome capacity reached")
)

type Result struct {
	Outcome Outcome
	Err     error
}

// Session owns mutations, not UI tasks. CloseAdmission and Wait deliberately do
// not cancel Apply: ordinary quit must preserve a potentially committed result.
type Session struct {
	mu          deadlock.Mutex
	ctx         context.Context
	cancel      context.CancelFunc
	backend     Lifecycle
	closed      bool
	interrupted bool
	active      chan struct{}
	consumed    map[string]bool
	results     []Result
}

func NewSession(ctx context.Context, backend Lifecycle) *Session {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithCancel(ctx)
	return &Session{ctx: ctx, cancel: cancel, backend: backend, consumed: make(map[string]bool)}
}

// Admit atomically registers ownership before launching the actual goroutine.
// notify is optional and best-effort; a UI observer can never hold up shutdown.
// The caller must not close notify before Wait returns.
func (s *Session) Admit(review Review, notify chan<- Result) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.ctx.Err() != nil {
		s.closed = true
		return ErrSessionClosed
	}
	if s.backend == nil || review == nil {
		return ErrMutationUnavailable
	}
	if s.active != nil {
		return ErrSessionBusy
	}
	summary := review.Summary()
	id := "operation:" + summary.Operation.OperationID
	if summary.SessionKey != "" {
		if len(summary.SessionKey) > 128 || summary.Operation.OperationID != "" ||
			!(summary.Action == "attach" && summary.Attachment != nil && summary.Track == nil && summary.Initialize == nil && summary.Settings == nil ||
				summary.Action == "track" && summary.Track != nil && summary.Attachment == nil && summary.Initialize == nil && summary.Settings == nil ||
				summary.Action == "initialize" && summary.Initialize != nil && summary.Track == nil && summary.Attachment == nil && summary.Settings == nil ||
				summary.Action == "settings" && summary.Settings != nil && summary.Attachment == nil && summary.Track == nil && summary.Initialize == nil &&
					(summary.Settings.Document == "placement" || summary.Settings.Document == "labels")) {
			return ErrMutationUnavailable
		}
		id = "session:" + summary.SessionKey
	} else if summary.Action == "attach" || summary.Action == "track" || summary.Action == "initialize" || summary.Action == "settings" || summary.Settings != nil {
		return ErrMutationUnavailable
	} else if summary.Operation.OperationID == "" {
		return ErrReviewConsumed
	}
	if s.consumed[id] {
		return ErrReviewConsumed
	}
	if len(s.results) >= MaxSessionOutcomes {
		return ErrSessionCapacity
	}
	s.consumed[id] = true
	done := make(chan struct{})
	s.active = done
	ctx, cancel := context.WithTimeout(s.ctx, 120*time.Second)
	go utils.Safe(func() {
		outcome, err := s.backend.Apply(ctx, review)
		result := Result{Outcome: CloneOutcome(outcome), Err: err}
		s.mu.Lock()
		s.results = append(s.results, result)
		s.mu.Unlock()
		if notify != nil {
			select {
			case notify <- Result{Outcome: CloneOutcome(result.Outcome), Err: err}:
			default:
			}
		}
		cancel()
		s.mu.Lock()
		s.active = nil
		close(done)
		s.mu.Unlock()
	})
	return nil
}

func (s *Session) Busy() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.active != nil
}

// Done snapshots the current admission, not a later operation. Outcome retention
// and nonblocking notification finish before this channel closes.
func (s *Session) Done() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active != nil {
		return s.active
	}
	done := make(chan struct{})
	close(done)
	return done
}

// Generation changes synchronously on admission, so reads spanning an Apply
// can be discarded even if their UI completion arrives after Apply finishes.
func (s *Session) Generation() uint64 {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return uint64(len(s.consumed))
}

func (s *Session) Err() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.interrupted {
		return context.Canceled
	}
	return s.ctx.Err()
}

func (s *Session) CloseAdmission() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
}

// Cancel is reserved for explicit OS-session cancellation or physical Ctrl-C.
func (s *Session) Cancel() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.closed = true
	s.interrupted = true
	s.cancel()
	s.mu.Unlock()
}

func (s *Session) Wait() {
	if s == nil {
		return
	}
	s.mu.Lock()
	done := s.active
	s.mu.Unlock()
	if done != nil {
		<-done
	}
}

func (s *Session) Results() []Result {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	result := make([]Result, len(s.results))
	for i, r := range s.results {
		result[i] = Result{Outcome: CloneOutcome(r.Outcome), Err: r.Err}
	}
	return result
}

func (s *Session) Outcomes() []Outcome {
	results := s.Results()
	outcomes := make([]Outcome, len(results))
	for i, result := range results {
		outcomes[i] = result.Outcome
	}
	return outcomes
}
