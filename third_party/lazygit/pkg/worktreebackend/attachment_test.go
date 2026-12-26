package worktreebackend

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type attachmentSessionReview struct{ summary ReviewSummary }

func (r attachmentSessionReview) Summary() ReviewSummary { return CloneReviewSummary(r.summary) }

func attachmentSessionCapability(key string) attachmentSessionReview {
	return attachmentSessionReview{summary: ReviewSummary{
		SessionKey: key, Action: "attach", Path: "/target", Attachment: &AttachReviewSummary{
			Paths: []AttachPath{{Path: "local.env", Kind: "file", State: "missing"}}, Parents: []string{"local"},
		}, Warnings: []string{"original"},
	}}
}

func TestAttachmentSessionKeysAreNotDurableOperationIDs(t *testing.T) {
	session := NewSession(context.Background(), &sessionBackend{apply: func(_ context.Context, review Review) (Outcome, error) {
		summary := review.Summary()
		if summary.SessionKey != "" {
			return Outcome{
				SessionLocal: true, SessionKey: summary.SessionKey, TargetPath: summary.Path,
				Action: "attach", Disposition: "unknown", Unconfirmed: true, AttachmentEffects: &AttachEffects{MetadataUnconfirmed: true},
			}, errors.New("uncertain")
		}
		return Outcome{Operation: summary.Operation, Action: "create", Disposition: "succeeded"}, nil
	}})
	local := attachmentSessionCapability("same")
	require.NoError(t, session.Admit(local, nil))
	session.Wait()
	// Equal text in the durable and session-local namespaces must not collide.
	require.NoError(t, session.Admit(sessionReview{id: "same"}, nil))
	session.Wait()
	assert.ErrorIs(t, session.Admit(local, nil), ErrReviewConsumed)
	assert.ErrorIs(t, session.Admit(sessionReview{id: "same"}, nil), ErrReviewConsumed)
	results := session.Results()
	require.Len(t, results, 2)
	assert.Empty(t, results[0].Outcome.Operation.OperationID)
	assert.Nil(t, results[0].Outcome.Receipt)
	assert.True(t, results[0].Outcome.Unconfirmed, "later durable success cannot erase attachment uncertainty")
	assert.Equal(t, "same", results[0].Outcome.SessionKey)
	assert.Equal(t, "same", results[1].Outcome.Operation.OperationID)
	results[0].Outcome.AttachmentEffects.MetadataUnconfirmed = false
	assert.True(t, session.Results()[0].Outcome.AttachmentEffects.MetadataUnconfirmed)
	assert.EqualValues(t, 2, session.Generation())
}

func TestAttachmentSessionRejectsAmbiguousOrMissingIdentity(t *testing.T) {
	for _, bad := range []string{"both IDs", "missing key", "wrong action", "missing summary", "oversized key"} {
		t.Run(bad, func(t *testing.T) {
			session := NewSession(context.Background(), &sessionBackend{apply: func(context.Context, Review) (Outcome, error) {
				t.Error("invalid attachment identity admitted")
				return Outcome{}, nil
			}})
			review := attachmentSessionCapability("local")
			switch bad {
			case "both IDs":
				review.summary.Operation.OperationID = "not-a-durable-attachment"
			case "missing key":
				review.summary.SessionKey = ""
				review.summary.Operation.OperationID = "not-a-durable-attachment"
			case "wrong action":
				review.summary.Action = "remove"
			case "missing summary":
				review.summary.Attachment = nil
			case "oversized key":
				review.summary.SessionKey = strings.Repeat("x", 129)
			}
			assert.ErrorIs(t, session.Admit(review, nil), ErrMutationUnavailable)
			assert.Zero(t, session.Generation())
			assert.Empty(t, session.Results())
		})
	}
}

func TestAttachmentSessionSharesCapacityAndSummaryIsDetached(t *testing.T) {
	session := NewSession(context.Background(), &sessionBackend{apply: func(_ context.Context, review Review) (Outcome, error) {
		summary := review.Summary()
		return Outcome{Operation: summary.Operation, SessionLocal: summary.SessionKey != "", SessionKey: summary.SessionKey, Action: summary.Action}, nil
	}})
	for i := range MaxSessionOutcomes {
		var review Review = attachmentSessionCapability(fmt.Sprint(i))
		if i%2 == 0 {
			review = sessionReview{id: fmt.Sprint(i)}
		}
		require.NoError(t, session.Admit(review, nil))
		session.Wait()
	}
	assert.ErrorIs(t, session.Admit(attachmentSessionCapability("overflow"), nil), ErrSessionCapacity)
	assert.ErrorIs(t, session.Admit(sessionReview{id: "overflow"}, nil), ErrSessionCapacity)
	assert.Len(t, session.Results(), MaxSessionOutcomes)
	review := attachmentSessionCapability("copy")
	copy := review.Summary()
	copy.Attachment.Paths[0].Path = "changed"
	copy.Attachment.Parents[0] = "changed"
	copy.Warnings[0] = "changed"
	assert.Equal(t, "local.env", review.Summary().Attachment.Paths[0].Path)
	assert.Equal(t, "local", review.Summary().Attachment.Parents[0])
	assert.Equal(t, "original", review.Summary().Warnings[0])
}

func TestAttachmentSessionOrdinaryQuitAndCancellationStillJoin(t *testing.T) {
	started, released := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(released) })
	defer release()
	var applyContext context.Context
	session := NewSession(context.Background(), &sessionBackend{apply: func(ctx context.Context, review Review) (Outcome, error) {
		applyContext = ctx
		close(started)
		<-released
		return Outcome{
			SessionLocal: true, SessionKey: review.Summary().SessionKey, Unconfirmed: true,
			AttachmentEffects: &AttachEffects{MetadataInitialized: true},
		}, ctx.Err()
	}})
	require.NoError(t, session.Admit(attachmentSessionCapability("active"), nil))
	<-started
	session.CloseAdmission()
	assert.NoError(t, applyContext.Err(), "ordinary quit must not cancel an admitted attachment")
	done := session.Done()
	session.Cancel()
	assert.ErrorIs(t, applyContext.Err(), context.Canceled)
	select {
	case <-done:
		t.Fatal("cancellation must join rather than pretending effects stopped")
	default:
	}
	release()
	<-done
	require.Len(t, session.Results(), 1)
	assert.True(t, session.Results()[0].Outcome.AttachmentEffects.MetadataInitialized)
	assert.True(t, session.Results()[0].Outcome.Unconfirmed)
}
