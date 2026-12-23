package capture

import (
	"context"
	"runtime"
	"strings"
	"testing"
)

func TestObserveAffectedUnsupportedPlatform(t *testing.T) {
	if runtime.GOOS == "linux" || runtime.GOOS == "darwin" && runtime.GOARCH == "arm64" {
		t.Skip("supported platform")
	}
	selected := Selection{Root: RootRef{Path: "/nonexistent-observation-root", Identity: "1:2"}, Paths: []string{"file"}, Excluded: []string{}}
	approval := Approval{Approved: true, Root: selected.Root, PolicyDigest: strings.Repeat("a", 64), Paths: []string{"file"}, Excluded: []string{}}
	// Windows cannot represent the POSIX root spelling; on that target use an
	// explicit native absolute path so rejection reaches the platform gate.
	if runtime.GOOS == "windows" {
		selected.Root.Path = `C:\nonexistent-observation-root`
		approval.Root = selected.Root
	}
	got, err := ObserveAffected(context.Background(), selected, approval)
	if got != nil || err != ErrUnsupported {
		t.Fatalf("unsupported observation: %+v %v", got, err)
	}
}
