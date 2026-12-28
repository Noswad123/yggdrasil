package worktreebackend

import "context"

// OperationInspector is an optional repository-scoped read. Inspection is not
// admitted through Session and cannot grant mutation or recovery authority.
type OperationInspector interface {
	InspectOperation(context.Context, Source, string) (Inspection, error)
}

// InspectedReceipt contains allowlisted historical facts only. SourceDir is the
// recorded original source, which can differ from the current lookup checkout.
// It does not assert that either the recorded source or target still exists.
type InspectedReceipt struct {
	SourceDir string
	Summary   ReceiptSummary
}

// Inspection.Disposition describes the native inspection response, NOT success
// of the recorded operation. A successful ordinary read can contain prepared,
// partial or uncertain historical evidence. No raw plans/receipts cross this API.
type Inspection struct {
	Source              Source
	OperationID         string
	Disposition         string
	Historical          bool
	Receipt             *InspectedReceipt
	PresentationReceipt *InspectedReceipt
	Error               *NativeError
}

func CloneInspection(value Inspection) Inspection {
	if value.Receipt != nil {
		receipt := *value.Receipt
		value.Receipt = &receipt
	}
	if value.PresentationReceipt != nil {
		receipt := *value.PresentationReceipt
		value.PresentationReceipt = &receipt
	}
	if value.Error != nil {
		err := *value.Error
		value.Error = &err
	}
	return value
}

// ValidInspectionOperationID accepts only a complete lowercase canonical UUID,
// matching the native read contract. Never normalize operator-supplied identity.
func ValidInspectionOperationID(value string) bool {
	if len(value) != 36 {
		return false
	}
	for i, c := range value {
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if c != '-' {
				return false
			}
		} else if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return value[14] >= '1' && value[14] <= '8' &&
		(value[19] == '8' || value[19] == '9' || value[19] == 'a' || value[19] == 'b')
}
