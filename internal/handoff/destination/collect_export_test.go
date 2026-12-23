//go:build linux && (amd64 || arm64)

package destination

import (
	"context"
	"path/filepath"
	"testing"

	"yggdrasil/internal/handoff"
)

// PublishedCollectFixture is a test-only bridge, not a runtime storage override.
// The external test checks its runner's disk-backed TMPDIR before calling this.
// Publication uses the real Stage engine and the existing private fake backing
// proof for already-owned fixture files; it does not qualify native hardware.
func PublishedCollectFixture(t *testing.T) (RootRef, handoff.Export, WorkspaceReceipt, string) {
	t.Helper()
	f, receipt := publishedFixture(t,
		stageTreeTestFile{path: "deleted", data: "gone\n"},
		stageTreeTestFile{path: "mode", data: "mode\n"},
		stageTreeTestFile{path: "modified", data: "old\n"},
		stageTreeTestFile{path: "unchanged", data: "same\n"})
	i, err := InspectRoot(context.Background(), f.root)
	if err != nil {
		t.Fatal(err)
	}
	ref := i.Ref()
	if err := i.Close(); err != nil {
		t.Fatal(err)
	}
	return ref, f.manifest, receipt, filepath.Join(f.namespace, "source")
}
