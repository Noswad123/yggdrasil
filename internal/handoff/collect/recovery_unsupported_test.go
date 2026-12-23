//go:build !linux && !darwin

package collect

import (
	"context"
	"errors"
	"io"
	"testing"
)

type recoveryUnsupportedInput struct{ closes int }

func (*recoveryUnsupportedInput) Read([]byte) (int, error) { return 0, io.EOF }
func (r *recoveryUnsupportedInput) Close() error           { r.closes++; return nil }

func TestRecoveryUnsupportedOwnsInput(t *testing.T) {
	input := &recoveryUnsupportedInput{}
	r, err := Retain(context.Background(), "/unused", RecoverySpec{}, input)
	if r != (RecoveryReceipt{}) || !errors.Is(err, ErrRecovery) || input.closes != 1 {
		t.Fatalf("%+v %v closes=%d", r, err, input.closes)
	}
}
