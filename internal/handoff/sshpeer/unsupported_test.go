//go:build (!linux || (!amd64 && !arm64)) && (!darwin || !arm64)

package sshpeer

import (
	"context"
	"errors"
	"testing"

	"yggdrasil/internal/handoff/peer"
)

// All paths are deliberately nonexistent. Platform refusal must precede any
// artifact effect; this also keeps the package's unsupported API compile-checked.
func TestUnsupportedBeforeArtifactEffects(t *testing.T) {
	p, err := New(context.Background(), testProfile(), testConfig())
	if p != nil || !errors.Is(err, ErrUnsupported) {
		t.Fatalf("peer=%v err=%v", p, err)
	}
	if _, err := testPeer().Identity(context.Background()); !errors.Is(err, ErrUnsupported) {
		t.Fatal(err)
	}
	if _, err := testPeer().Control(context.Background(), peer.ControlRequest{Kind: "capabilities"}); !errors.Is(err, ErrUnsupported) {
		t.Fatal(err)
	}
	if s, err := testPeer().StartReceive(context.Background(), testApproval()); s != nil || !errors.Is(err, ErrUnsupported) {
		t.Fatal(err)
	}
}
