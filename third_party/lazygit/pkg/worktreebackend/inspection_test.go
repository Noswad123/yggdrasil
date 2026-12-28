package worktreebackend

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestInspectionOperationIDIsExact(t *testing.T) {
	id := "12345678-abcd-4123-8123-123456789abc"
	assert.True(t, ValidInspectionOperationID(id))
	assert.True(t, ValidInspectionOperationID("12345678-abcd-8123-b123-123456789abc"))
	for _, invalid := range []string{
		"", " " + id, id + " ", id + "\n", strings.ToUpper(id), strings.ReplaceAll(id, "-", ""),
		"12345678-abcd-0123-8123-123456789abc", "12345678-abcd-9123-8123-123456789abc", "12345678-abcd-4123-c123-123456789abc",
		"settings-" + id, id[:35], id[:35] + "\x1b", "12345678-abcd-4123-8123-123456789abé",
	} {
		assert.False(t, ValidInspectionOperationID(invalid), "%q", invalid)
	}
}

func TestInspectionCloneOwnsDisplayValues(t *testing.T) {
	value := Inspection{
		Source: Source{SourceDir: "/current"}, OperationID: "12345678-abcd-4123-8123-123456789abc", Disposition: "succeeded", Historical: true,
		Receipt:             &InspectedReceipt{SourceDir: "/original", Summary: ReceiptSummary{Status: "uncertain", Phases: Phases{Git: "unknown"}}},
		PresentationReceipt: &InspectedReceipt{SourceDir: "/original", Summary: ReceiptSummary{Status: "prepared"}},
		Error:               &NativeError{Code: "outcome_unknown", Message: "historical evidence only"},
	}
	copy := CloneInspection(value)
	copy.Receipt.Summary.Phases.Git = "succeeded"
	copy.PresentationReceipt.SourceDir = "/changed"
	copy.Error.Message = "changed"
	assert.Equal(t, "unknown", value.Receipt.Summary.Phases.Git)
	assert.Equal(t, "/original", value.PresentationReceipt.SourceDir)
	assert.Equal(t, "historical evidence only", value.Error.Message)
	assert.Equal(t, Inspection{}, CloneInspection(Inspection{}))
}
