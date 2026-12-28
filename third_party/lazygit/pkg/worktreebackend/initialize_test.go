package worktreebackend

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func initializeSessionCapability(key string) attachmentSessionReview {
	return attachmentSessionReview{summary: ReviewSummary{
		SessionKey: key, Action: "initialize", Path: "/data/store",
		Initialize: &PrivateInitializeReviewSummary{DataRoot: "/data", StoreRoot: "/data/store", Parents: []string{"/data"}},
	}}
}

func TestInitializeSessionKeysCloningAndRetention(t *testing.T) {
	s := NewSession(context.Background(), &sessionBackend{apply: func(_ context.Context, r Review) (Outcome, error) {
		summary := r.Summary()
		if summary.Initialize != nil {
			return Outcome{
				Action: "initialize", SessionLocal: true, SessionKey: summary.SessionKey, TargetPath: summary.Path,
				Disposition: "unknown", Unconfirmed: true, InitializeEffects: &PrivateInitializeEffects{Publication: "confirmed", Durability: "unconfirmed"},
			}, errors.New("uncertain")
		}
		return Outcome{Operation: summary.Operation, SessionLocal: summary.SessionKey != "", SessionKey: summary.SessionKey, Action: summary.Action, Disposition: "succeeded"}, nil
	}})
	r := initializeSessionCapability("initialize-local")
	copy := r.Summary()
	copy.Initialize.Parents[0] = "/changed"
	assert.Equal(t, "/data", r.Summary().Initialize.Parents[0])
	for _, review := range []Review{r, trackSessionCapability("track-local"), attachmentSessionCapability("attach-local"), sessionReview{id: "initialize-local"}} {
		require.NoError(t, s.Admit(review, nil))
		s.Wait()
	}
	assert.ErrorIs(t, s.Admit(r, nil), ErrReviewConsumed)
	results := s.Results()
	require.Len(t, results, 4)
	assert.Empty(t, results[0].Outcome.Operation.OperationID)
	assert.Nil(t, results[0].Outcome.Receipt)
	assert.True(t, results[0].Outcome.Unconfirmed, "later operations cannot erase setup uncertainty")
	results[0].Outcome.InitializeEffects.Publication = "changed"
	assert.Equal(t, "confirmed", s.Results()[0].Outcome.InitializeEffects.Publication)
	assert.EqualValues(t, 4, s.Generation())
}

func TestInitializeSessionRejectsAmbiguousSummaries(t *testing.T) {
	for _, kind := range []string{"attachment", "track", "missing summary", "missing key", "both IDs", "wrong action"} {
		t.Run(kind, func(t *testing.T) {
			s := NewSession(context.Background(), &sessionBackend{apply: func(context.Context, Review) (Outcome, error) {
				t.Error("ambiguous setup summary reached Apply")
				return Outcome{}, nil
			}})
			r := initializeSessionCapability("initialize-local")
			switch kind {
			case "attachment":
				r.summary.Attachment = &AttachReviewSummary{}
			case "track":
				r.summary.Track = &TrackReviewSummary{}
			case "missing summary":
				r.summary.Initialize = nil
			case "missing key":
				r.summary.SessionKey = ""
				r.summary.Operation.OperationID = "not-a-durable-setup"
			case "both IDs":
				r.summary.Operation.OperationID = "not-a-durable-setup"
			case "wrong action":
				r.summary.Action = "track"
			}
			assert.ErrorIs(t, s.Admit(r, nil), ErrMutationUnavailable)
			assert.Zero(t, s.Generation())
			assert.Empty(t, s.Results())
		})
	}
}
