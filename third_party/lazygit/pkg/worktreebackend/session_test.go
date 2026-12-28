package worktreebackend

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type sessionReview struct{ id string }

func (r sessionReview) Summary() ReviewSummary {
	return ReviewSummary{Operation: Operation{OperationID: r.id}}
}

type sessionBackend struct {
	apply func(context.Context, Review) (Outcome, error)
}

func (*sessionBackend) PrepareCreate(context.Context, Source, CreateOptions) (Preparation, error) {
	panic("unexpected prepare")
}

func (*sessionBackend) PrepareRemove(context.Context, Selection, RemoveOptions) (Preparation, error) {
	panic("unexpected prepare")
}

func (b *sessionBackend) Apply(ctx context.Context, r Review) (Outcome, error) {
	return b.apply(ctx, r)
}

func TestSessionNilBackendAndQuitBeforeScheduling(t *testing.T) {
	s := NewSession(nil, nil) //nolint:staticcheck // Exercise the constructor's nil-context fallback deliberately.
	assert.ErrorIs(t, s.Admit(sessionReview{"one"}, nil), ErrMutationUnavailable)
	s.CloseAdmission()
	assert.ErrorIs(t, s.Admit(sessionReview{"one"}, nil), ErrSessionClosed)
	s.Wait()
	assert.NoError(t, s.Err(), "ordinary closure is not interruption")
	s.CloseAdmission()
	s.Wait()
}

func TestSessionDoneGenerationAndInterruptionContext(t *testing.T) {
	release := make(chan struct{})
	releaseApply := sync.OnceFunc(func() { close(release) })
	defer releaseApply()
	s := NewSession(context.Background(), &sessionBackend{apply: func(ctx context.Context, _ Review) (Outcome, error) {
		<-ctx.Done()
		<-release
		return Outcome{Unconfirmed: true}, ctx.Err()
	}})
	assert.Zero(t, s.Generation())
	select {
	case <-s.Done():
	default:
		t.Fatal("idle Done must already be closed")
	}
	require.NoError(t, s.Admit(sessionReview{"done"}, nil))
	assert.EqualValues(t, 1, s.Generation())
	done := s.Done()
	s.CloseAdmission()
	assert.NoError(t, s.Err())
	s.Cancel()
	assert.ErrorIs(t, s.Err(), context.Canceled)
	select {
	case <-done:
		t.Fatal("cancellation must not pretend Apply has joined")
	default:
	}
	releaseApply()
	<-done
	s.Wait()
	require.Len(t, s.Results(), 1)
	assert.True(t, s.Outcomes()[0].Unconfirmed)
	assert.EqualValues(t, 1, s.Generation())
}

func TestSessionOneShotBusyDelayedApplyAndOrdinaryQuitJoin(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	failure := errors.New("typed failure")
	s := NewSession(context.Background(), &sessionBackend{apply: func(ctx context.Context, r Review) (Outcome, error) {
		close(started)
		<-release
		assert.NoError(t, ctx.Err(), "ordinary quit must not cancel Apply")
		return Outcome{Operation: r.Summary().Operation, Unconfirmed: true, Warnings: []string{"unknown"}}, failure
	}})
	notify := make(chan Result) // An absent UI receiver must never block ownership.
	require.NoError(t, s.Admit(sessionReview{"one"}, notify))
	assert.True(t, s.Busy(), "ownership is synchronous, before worker scheduling")
	assert.ErrorIs(t, s.Admit(sessionReview{"two"}, nil), ErrSessionBusy)
	<-started
	s.CloseAdmission()
	joined := make(chan struct{})
	go func() { s.Wait(); close(joined) }()
	select {
	case <-joined:
		t.Fatal("joined before Apply returned")
	default:
	}
	close(release)
	select {
	case <-joined:
	case <-time.After(time.Second):
		t.Fatal("UI observer blocked join")
	}
	require.Len(t, s.Results(), 1)
	assert.ErrorIs(t, s.Results()[0].Err, failure)
	assert.True(t, s.Outcomes()[0].Unconfirmed)
	assert.False(t, s.Busy())
}

func TestSessionOneShotAndAllOutcomesRetained(t *testing.T) {
	s := NewSession(context.Background(), &sessionBackend{apply: func(_ context.Context, r Review) (Outcome, error) {
		return Outcome{Operation: r.Summary().Operation, Unconfirmed: r.Summary().Operation.OperationID == "0", Warnings: []string{"original"}, Phases: &Phases{Git: "complete"}}, nil
	}})
	for i := range MaxSessionOutcomes {
		require.NoError(t, s.Admit(sessionReview{fmt.Sprint(i)}, nil))
		s.Wait()
	}
	assert.ErrorIs(t, s.Admit(sessionReview{"0"}, nil), ErrReviewConsumed)
	assert.ErrorIs(t, s.Admit(sessionReview{"overflow"}, nil), ErrSessionCapacity)
	outcomes := s.Outcomes()
	require.Len(t, outcomes, MaxSessionOutcomes)
	assert.True(t, outcomes[0].Unconfirmed, "later success must not erase uncertainty")
	assert.False(t, outcomes[MaxSessionOutcomes-1].Unconfirmed)
	outcomes[0].Warnings[0] = "changed"
	outcomes[0].Phases.Git = "changed"
	assert.Equal(t, "original", s.Outcomes()[0].Warnings[0])
	assert.Equal(t, "complete", s.Outcomes()[0].Phases.Git)
}

func TestSessionExplicitCancelJoinsIgnoringCancellation(t *testing.T) {
	started, canceled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	s := NewSession(context.Background(), &sessionBackend{apply: func(ctx context.Context, _ Review) (Outcome, error) {
		close(started)
		<-ctx.Done()
		close(canceled)
		<-release // Even an uncooperative backend must be joined.
		return Outcome{Unconfirmed: true}, ctx.Err()
	}})
	require.NoError(t, s.Admit(sessionReview{"one"}, nil))
	<-started
	s.Cancel()
	<-canceled
	assert.True(t, s.Busy())
	assert.ErrorIs(t, s.Admit(sessionReview{"two"}, nil), ErrSessionClosed)
	close(release)
	s.Wait()
	assert.ErrorIs(t, s.Results()[0].Err, context.Canceled)
}

func TestSessionSignalBeforeAdmissionAndAdmissionRace(t *testing.T) {
	for range 100 {
		ctx, cancel := context.WithCancel(context.Background())
		s := NewSession(ctx, &sessionBackend{apply: func(ctx context.Context, _ Review) (Outcome, error) {
			<-ctx.Done()
			return Outcome{Unconfirmed: true}, ctx.Err()
		}})
		var wg sync.WaitGroup
		wg.Add(1)
		go func() { defer wg.Done(); cancel() }()
		err := s.Admit(sessionReview{"race"}, nil)
		wg.Wait()
		if err != nil {
			require.ErrorIs(t, err, ErrSessionClosed)
		}
		s.CloseAdmission()
		s.Wait()
		assert.ErrorIs(t, s.Admit(sessionReview{"later"}, nil), ErrSessionClosed)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s := NewSession(ctx, &sessionBackend{apply: func(context.Context, Review) (Outcome, error) {
		t.Fatal("applied after canceled admission")
		return Outcome{}, nil
	}})
	assert.ErrorIs(t, s.Admit(sessionReview{"one"}, nil), ErrSessionClosed)
}
