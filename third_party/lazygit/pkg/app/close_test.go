package app

import (
	"errors"
	"io"
	"testing"

	"github.com/stretchr/testify/assert"
)

type closeFunc func() error

func (f closeFunc) Close() error { return f() }

func TestAppCloseIsIdempotentAndClosesAfterFailure(t *testing.T) {
	calls := 0
	failure := errors.New("close failed")
	a := &App{closers: []io.Closer{
		closeFunc(func() error { calls++; return failure }),
		closeFunc(func() error { calls++; return nil }),
	}}
	assert.ErrorIs(t, a.Close(), failure)
	assert.ErrorIs(t, a.Close(), failure)
	assert.Equal(t, 2, calls)
}
