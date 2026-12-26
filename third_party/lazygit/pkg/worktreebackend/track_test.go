package worktreebackend

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func trackSessionCapability(key string) attachmentSessionReview {
	return attachmentSessionReview{summary: ReviewSummary{
		SessionKey: key, Action: "track", Path: "/checkout/local.env",
		Track: &TrackReviewSummary{CheckoutDir: "/checkout", RelativePath: "local.env", BackupRef: "imports/track-original/original", CentralParents: []string{"local"}},
	}}
}

func TestTrackSessionIdentityCloningAndRetention(t *testing.T) {
	s := NewSession(context.Background(), &sessionBackend{apply: func(_ context.Context, review Review) (Outcome, error) {
		summary := review.Summary()
		if summary.Track != nil {
			return Outcome{
				SessionLocal: true, SessionKey: summary.SessionKey, Action: "track", Disposition: "unknown", Unconfirmed: true,
				TrackEffects: &TrackEffects{RelativePath: summary.Track.RelativePath, BackupRef: summary.Track.BackupRef, Central: "confirmed", Config: "not_attempted"},
			}, errors.New("uncertain import")
		}
		return Outcome{Operation: summary.Operation, Action: summary.Action, Disposition: "succeeded"}, nil
	}})
	track := trackSessionCapability("track-local")
	copy := track.Summary()
	copy.Track.CentralParents[0] = "changed"
	copy.Track.RelativePath = "changed"
	assert.Equal(t, "local", track.Summary().Track.CentralParents[0])
	assert.Equal(t, "local.env", track.Summary().Track.RelativePath)
	require.NoError(t, s.Admit(track, nil))
	s.Wait()
	require.NoError(t, s.Admit(attachmentSessionCapability("attach-local"), nil))
	s.Wait()
	require.NoError(t, s.Admit(sessionReview{id: "track-local"}, nil))
	s.Wait()
	assert.ErrorIs(t, s.Admit(track, nil), ErrReviewConsumed)
	results := s.Results()
	require.Len(t, results, 3)
	assert.True(t, results[0].Outcome.Unconfirmed, "later Attach/create success does not erase import uncertainty")
	assert.Nil(t, results[0].Outcome.Receipt)
	assert.Empty(t, results[0].Outcome.Operation.OperationID)
	results[0].Outcome.TrackEffects.Central = "changed"
	assert.Equal(t, "confirmed", s.Results()[0].Outcome.TrackEffects.Central)
	assert.EqualValues(t, 3, s.Generation())
}

func TestTrackSessionRejectsAmbiguousSummaries(t *testing.T) {
	for _, bad := range []string{"both summaries", "both IDs", "missing summary", "missing session key", "wrong action"} {
		t.Run(bad, func(t *testing.T) {
			s := NewSession(context.Background(), &sessionBackend{apply: func(context.Context, Review) (Outcome, error) {
				t.Error("ambiguous import identity reached Apply")
				return Outcome{}, nil
			}})
			r := trackSessionCapability("track-local")
			switch bad {
			case "both summaries":
				r.summary.Attachment = &AttachReviewSummary{}
			case "both IDs":
				r.summary.Operation.OperationID = "not-a-durable-import"
			case "missing summary":
				r.summary.Track = nil
			case "missing session key":
				r.summary.SessionKey = ""
				r.summary.Operation.OperationID = "not-a-durable-import"
			case "wrong action":
				r.summary.Action = "attach"
			}
			assert.ErrorIs(t, s.Admit(r, nil), ErrMutationUnavailable)
			assert.Zero(t, s.Generation())
			assert.Empty(t, s.Results())
		})
	}
}
