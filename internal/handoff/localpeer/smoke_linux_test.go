//go:build linux && (amd64 || arm64)

package localpeer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
	"time"

	"yggdrasil/internal/handoff/helper"
	"yggdrasil/internal/handoff/peer"
)

func TestRealHelperMetadataSmoke(t *testing.T) {
	name := os.Getenv("YGG_LOCALPEER_REAL_HELPER")
	if name == "" {
		t.Skip("parent-owned real-helper smoke lane not selected")
	}
	tmp := os.Getenv("TMPDIR")
	if !filepath.IsAbs(name) || !filepath.IsAbs(tmp) || filepath.Dir(name) != filepath.Dir(tmp) || filepath.Base(name) != "ygg-handoff-helper" {
		t.Fatal("smoke requires exact parent-owned run artifact")
	}
	// The parent creates and owns this bounded development binary, never a
	// downloaded/received executable or installed/user-selected application.
	data, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	work := filepath.Join(base, "work")
	root := filepath.Join(base, "root")
	for _, dir := range []string{base, work, root} {
		if dir != base {
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Chmod(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	p, err := New(ctx, Config{Identity: peer.Identity{ID: "owned-real-helper", HelperDigest: hex.EncodeToString(sum[:])}, HelperPath: name, WorkDir: work})
	if err != nil {
		t.Fatal(err)
	}
	control, err := p.Control(ctx, peer.ControlRequest{Kind: "capabilities"})
	if err != nil || !control.EOF || !control.Exit.Known || control.Exit.Code != 0 {
		t.Fatalf("real-helper capabilities: %+v %v", control, err)
	}
	caps, err := helper.DecodeCapabilities(bytes.NewReader(control.Output))
	if err != nil || caps.ReceiveQualification != "synthetic_only_native_pending" || caps.SourceApply {
		t.Fatalf("unexpected candidate capabilities: %+v %v", caps, err)
	}
	control, err = p.Control(ctx, peer.ControlRequest{Kind: "inspect-root", Root: root})
	if err != nil || !control.EOF || !control.Exit.Known || control.Exit.Code != 0 {
		t.Fatalf("real-helper metadata: %+v %v", control, err)
	}
	inspection, err := helper.DecodeReceiveResponse(bytes.NewReader(control.Output))
	if err != nil || inspection.Inspection == nil || inspection.Inspection.BackingQualified || inspection.Disposition != "root_inspected" {
		t.Fatalf("metadata smoke claimed backing: %+v %v", inspection, err)
	}
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 0 {
		t.Fatal("metadata inspection created destination state", err)
	}
}
