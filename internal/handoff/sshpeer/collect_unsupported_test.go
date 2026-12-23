//go:build (!linux || (!amd64 && !arm64)) && (!darwin || !arm64)

package sshpeer

import (
	"context"
	"errors"
	"testing"
)

func TestCollectUnsupportedBeforeLocalArtifactEffects(t *testing.T) {
	ctx := context.Background()
	if p, err := NewCollect(ctx, testProfile(), collectTestConfig()); p != nil || !errors.Is(err, ErrUnsupported) {
		t.Fatalf("collect=%v err=%v", p, err)
	}
	p := collectTestPeer()
	if _, err := p.Identity(ctx); !errors.Is(err, ErrUnsupported) {
		t.Fatal(err)
	}
	if r, err := p.Capabilities(ctx); !errors.Is(err, ErrUnsupported) || r.EOF {
		t.Fatal(err)
	}
	i := collectTestIntent(1)
	d, err := i.Digest()
	if err != nil {
		t.Fatal(err)
	}
	if s, err := p.StartCapture(ctx, i, d, true, true); s != nil || !errors.Is(err, ErrUnsupported) {
		t.Fatal(err)
	}
}
