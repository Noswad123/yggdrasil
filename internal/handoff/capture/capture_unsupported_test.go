//go:build !linux && !darwin

package capture

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestUnsupportedCaptureFailsClosed(t *testing.T) {
	root := RootRef{Path: "/explicit/physical/source", Identity: "1:2"}
	if got, err := InspectRoot(root.Path); !errors.Is(err, ErrUnsupported) || got != (RootRef{}) {
		t.Fatalf("inspect: %+v %v", got, err)
	}
	selected := Selection{Root: root, Paths: []string{}, Excluded: []string{}}
	approved := Approval{Approved: true, Root: root, PolicyDigest: strings.Repeat("a", 64), Paths: []string{}, Excluded: []string{}}
	result, err := Capture(context.Background(), selected, approved)
	if !errors.Is(err, ErrUnsupported) || !reflect.DeepEqual(result, Result{}) {
		t.Fatalf("capture: %+v %v", result, err)
	}
}
