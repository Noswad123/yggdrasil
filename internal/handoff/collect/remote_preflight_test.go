//go:build linux || darwin

package collect

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/sshpeer"
	"yggdrasil/internal/handoff/start"
)

func TestRemotePreflightPrivacyCloseAndPositiveAbsence(t *testing.T) {
	for _, kind := range []string{"valid", "privacy", "close", "existing-collect", "existing-capture", "wrong-mode"} {
		t.Run(kind, func(t *testing.T) {
			parent := collectFixtureRoot(t)
			root := filepath.Join(parent, "recovery")
			if e := os.Mkdir(root, 0700); e != nil {
				t.Fatal(e)
			}
			ops := recoveryDefaultIO()
			closed := 0
			nativeClose := ops.close
			ops.close = func(f *os.File) error {
				closed++
				e := nativeClose(f)
				if kind == "close" {
					return errors.Join(e, ErrStorage)
				}
				return e
			}
			if kind == "privacy" {
				ops.privacy = func(*os.File) error { return ErrRecoveryPrivacy }
			}
			if kind == "existing-collect" || kind == "existing-capture" {
				prefix := "collect-"
				if kind == "existing-capture" {
					prefix = "capture-"
				}
				if e := os.Symlink("missing", filepath.Join(root, prefix+collectTestCapture)); e != nil {
					t.Fatal(e)
				}
			}
			if kind == "wrong-mode" {
				if e := os.Chmod(root, 0755); e != nil {
					t.Fatal(e)
				}
			}
			e := preflightRemoteRecoveryIO(context.Background(), root, collectTestCapture, ops)
			if kind == "valid" {
				if e != nil {
					t.Fatal(e)
				}
			} else if e == nil {
				t.Fatal("unsafe preflight succeeded")
			}
			if kind == "privacy" && !errors.Is(e, ErrRecoveryPrivacy) {
				t.Fatal(e)
			}
			if (kind == "existing-collect" || kind == "existing-capture") && !errors.Is(e, ErrRecoveryExists) {
				t.Fatal(e)
			}
			if closed == 0 {
				t.Fatal("did not close preflight descriptors")
			}
			if _, e := os.Lstat(filepath.Join(root, "collect-"+collectTestCapture, "ready.json")); !errors.Is(e, os.ErrNotExist) {
				t.Fatal("preflight created recovery", e)
			}
		})
	}
}

func TestRemoteRecoveryRootEntryLimit(t *testing.T) {
	for _, count := range []int{127, 128} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			in, base, d, source := remoteRetainedFixture(t)
			review := remoteReviewed(t, in, d)
			source.controls = 0
			peerCalls := 0
			newPeer := d.newPeer
			d.newPeer = func(ctx context.Context, p start.Profile, c sshpeer.CollectConfig) (remotePeer, error) {
				peerCalls++
				return newPeer(ctx, p, c)
			}
			for n := 0; n < count; n++ {
				// Dangling links count as entries without opening/adopting targets.
				if err := os.Symlink("unavailable", filepath.Join(in.RecoveryRoot, fmt.Sprintf("unrelated-%03d", n))); err != nil {
					t.Fatal(err)
				}
			}
			preflightErr := preflightRemoteRecovery(context.Background(), in.RecoveryRoot, in.CaptureID)
			if count == 128 {
				if !errors.Is(preflightErr, ErrRecovery) {
					t.Fatalf("full root preflight: %v", preflightErr)
				}
			} else if preflightErr != nil {
				t.Fatalf("127 entries must allow preflight: %v", preflightErr)
			}
			for _, prefix := range []string{"collect-", "capture-"} {
				if _, err := os.Lstat(filepath.Join(in.RecoveryRoot, prefix+in.CaptureID)); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("preflight created namespace: %v", err)
				}
			}
			collection := handoff.Collection{Contract: handoff.Contract, Version: 1, OperationID: base.OperationID, WorkspaceID: base.WorkspaceID, Incarnation: base.Incarnation, CaptureID: in.CaptureID, BaselineDigest: in.WorkspaceReceipt.ManifestDigest, Files: base.Files, Changes: []handoff.Change{}}
			source.wire = remoteTestWire(t, review.Intent, collection, map[string]string{"a.txt": "old", "d.txt": "gone", "mode.txt": "run"})
			result, err := recoverRemote(context.Background(), in, review, review.Digest, true, true, true, d)
			if count == 128 {
				if !errors.Is(err, ErrRecovery) || result.Recovery != nil || peerCalls != 0 || source.controls != 0 || source.starts != 0 {
					t.Fatalf("full root contacted source or retained recovery: result=%+v err=%v peers=%d controls=%d starts=%d", result, err, peerCalls, source.controls, source.starts)
				}
				for _, prefix := range []string{"collect-", "capture-"} {
					if _, err := os.Lstat(filepath.Join(in.RecoveryRoot, prefix+in.CaptureID)); !errors.Is(err, os.ErrNotExist) {
						t.Fatalf("full root created namespace: %v", err)
					}
				}
			} else if err != nil || result.Recovery == nil || result.Recovery.Disposition != "verified" || result.SourceApplied || source.starts != 1 {
				t.Fatalf("127 entries must allow actual Retain: result=%+v err=%v starts=%d", result, err, source.starts)
			}
			for n := 0; n < count; n++ {
				target, err := os.Readlink(filepath.Join(in.RecoveryRoot, fmt.Sprintf("unrelated-%03d", n)))
				if err != nil || target != "unavailable" {
					t.Fatalf("unrelated entry changed: target=%q err=%v", target, err)
				}
			}
		})
	}
}
