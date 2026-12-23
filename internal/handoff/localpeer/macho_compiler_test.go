package localpeer

import (
	"os"
	"path/filepath"
	"testing"
)

// The central runner may supply its own Darwin cross-build as a format fixture.
// This never executes that image or accepts an installed/operator executable.
func TestMachOCompilerFixture(t *testing.T) {
	name := os.Getenv("YGG_MACHO_TEST_IMAGE")
	if name == "" {
		t.Skip("parent-owned compiler fixture not selected")
	}
	tmp := os.Getenv("TMPDIR")
	if !filepath.IsAbs(tmp) || !filepath.IsAbs(name) || filepath.Clean(name) != name || filepath.Dir(name) != filepath.Dir(tmp) {
		t.Fatal("fixture must be an exact artifact in the parent-owned run directory")
	}
	physical, err := filepath.EvalSymlinks(name)
	if err != nil || physical != name {
		t.Fatal("fixture must have physical path spelling")
	}
	before, err := os.Lstat(name)
	if err != nil || !before.Mode().IsRegular() || before.Size() < 32 || before.Size() > MaxArtifactBytes {
		t.Fatal("invalid bounded compiler artifact")
	}
	f, err := os.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := f.Close(); err != nil {
			t.Error(err)
		}
	}()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(before, opened) || before.Size() != opened.Size() {
		t.Fatal("compiler artifact changed during open")
	}
	if !artifactMachO(f, opened.Size()) {
		t.Fatal("rejected parent-owned Darwin arm64 compiler output")
	}
	after, err := f.Stat()
	if err != nil || !os.SameFile(opened, after) || opened.Size() != after.Size() || !opened.ModTime().Equal(after.ModTime()) {
		t.Fatal("compiler artifact changed during format inspection")
	}
}
