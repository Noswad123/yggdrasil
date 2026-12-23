//go:build !linux || (!amd64 && !arm64)

package remotecollect

import (
	"bytes"
	"context"
	"testing"
)

func TestProducerUnsupportedBeforeIO(t *testing.T) {
	var out bytes.Buffer
	if err := Produce(context.Background(), testRequest(), &out); err != ErrUnsupported || out.Len() != 0 {
		t.Fatalf("unsupported producer: %v, %d bytes", err, out.Len())
	}
}
