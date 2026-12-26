package worktreebackend

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func settingsSessionCapability(key, document string) attachmentSessionReview {
	return attachmentSessionReview{summary: ReviewSummary{
		SessionKey: key, Action: "settings", Path: "/state/repo/preferences.json",
		Settings: &SettingsReviewSummary{Document: document, Previous: "old", Value: "new"},
	}}
}

func TestSettingsSessionAdmissionCloningAndRetention(t *testing.T) {
	s := NewSession(context.Background(), &sessionBackend{apply: func(_ context.Context, r Review) (Outcome, error) {
		summary := r.Summary()
		if summary.Settings != nil {
			return Outcome{
				Action: "settings", SessionLocal: true, SessionKey: summary.SessionKey, TargetPath: summary.Path,
				Disposition: "unknown", Unconfirmed: true, ExitCode: 1,
				SettingsEffects: &SettingsEffects{Document: summary.Settings.Document, Publication: "synced", NamespaceInitialized: true},
			}, errors.New("release uncertain")
		}
		return Outcome{Operation: summary.Operation, SessionKey: summary.SessionKey, Action: summary.Action, Disposition: "succeeded"}, nil
	}})
	r := settingsSessionCapability("settings-local", "labels")
	copy := r.Summary()
	copy.Settings.Value = "tampered"
	assert.Equal(t, "new", r.Summary().Settings.Value)
	for _, review := range []Review{r, settingsSessionCapability("placement-local", "placement"), initializeSessionCapability("initialize-local"), sessionReview{id: "settings-local"}} {
		require.NoError(t, s.Admit(review, nil))
		s.Wait()
	}
	assert.ErrorIs(t, s.Admit(r, nil), ErrReviewConsumed)
	results := s.Results()
	require.Len(t, results, 4)
	assert.Empty(t, results[0].Outcome.Operation.OperationID)
	assert.Nil(t, results[0].Outcome.Receipt)
	assert.True(t, results[0].Outcome.Unconfirmed)
	results[0].Outcome.SettingsEffects.Publication = "changed"
	assert.Equal(t, "synced", s.Outcomes()[0].SettingsEffects.Publication)
	assert.EqualValues(t, 4, s.Generation())

	value := SettingsSummary{Labels: LabelSettings{Ready: true, Values: map[string]string{"ref": "label"}}}
	detached := CloneSettingsSummary(value)
	detached.Labels.Values["ref"] = "changed"
	assert.Equal(t, "label", value.Labels.Values["ref"])
}

func TestSettingsSessionRejectsAmbiguousSummaries(t *testing.T) {
	for _, kind := range []string{"attachment", "track", "initialize", "missing summary", "missing key", "both IDs", "wrong action", "unknown document", "settings on attachment"} {
		t.Run(kind, func(t *testing.T) {
			s := NewSession(context.Background(), &sessionBackend{apply: func(context.Context, Review) (Outcome, error) {
				t.Error("ambiguous settings summary reached Apply")
				return Outcome{}, nil
			}})
			r := settingsSessionCapability("settings-local", "placement")
			switch kind {
			case "attachment":
				r.summary.Attachment = &AttachReviewSummary{}
			case "track":
				r.summary.Track = &TrackReviewSummary{}
			case "initialize":
				r.summary.Initialize = &PrivateInitializeReviewSummary{}
			case "missing summary":
				r.summary.Settings = nil
			case "missing key":
				r.summary.SessionKey = ""
				r.summary.Operation.OperationID = "not-a-durable-settings-action"
			case "both IDs":
				r.summary.Operation.OperationID = "not-a-durable-settings-action"
			case "wrong action":
				r.summary.Action = "track"
			case "unknown document":
				r.summary.Settings.Document = "all"
			case "settings on attachment":
				r.summary.Action = "attach"
				r.summary.Attachment = &AttachReviewSummary{}
			}
			assert.ErrorIs(t, s.Admit(r, nil), ErrMutationUnavailable)
			assert.Zero(t, s.Generation())
			assert.Empty(t, s.Results())
		})
	}
}
