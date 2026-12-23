//go:build linux || darwin

package collect

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"yggdrasil/internal/handoff/payload"
	"yggdrasil/internal/handoff/sshpeer"
	"yggdrasil/internal/handoff/start"
)

func remoteInputFiles(t *testing.T, in RemoteInputs) []string {
	t.Helper()
	root := filepath.Dir(in.RecoveryRoot)
	values := []any{in.Profile, map[string]any{"contract": "ygg.handoff.cli.v1", "version": 1, "disposition": "local_ready", "warning": "original command separately observed successful", "plan": nil, "local_start": in.LocalReady, "error": nil}, in.Policy, in.WorkspaceReceipt, in.SendReview, in.Transport}
	names := []string{"remote-profile.json", "remote-ready.json", "remote-policy.json", "remote-receipt.json", "remote-send.json", "remote-transport.json"}
	for n := range names {
		names[n] = filepath.Join(root, names[n])
		collectWrite(t, names[n], remoteJSON(t, values[n]))
	}
	return names
}

func loadRemoteTestFiles(in RemoteInputs, n []string) (RemoteInputs, error) {
	return LoadRemoteInputs(n[0], in.Profile.Remote.SSHHost, in.OperationID, in.CaptureID, n[1], n[2], n[3], n[4], n[5], in.RecoveryRoot)
}

func TestRemoteLoadStrictInputsAndFences(t *testing.T) {
	in, _, _, _ := remoteRetainedFixture(t)
	names := remoteInputFiles(t, in)
	loaded, e := loadRemoteTestFiles(in, names)
	if e != nil {
		t.Fatal(e)
	}
	want, _ := PreviewRemote(in)
	got, _ := PreviewRemote(loaded)
	if got.Digest != want.Digest {
		t.Fatal("loader changed historical selection")
	}
	if _, e = LoadRemoteInputs(names[0], "", in.OperationID, in.CaptureID, names[1], names[2], names[3], names[4], names[5], in.RecoveryRoot); e == nil {
		t.Fatal("v1 omitted mandatory machine")
	}
	for _, index := range []int{3, 5} {
		original, e := os.ReadFile(names[index])
		if e != nil {
			t.Fatal(e)
		}
		var fields map[string]json.RawMessage
		if e = json.Unmarshal(original, &fields); e != nil {
			t.Fatal(e)
		}
		for key := range fields {
			t.Run(filepath.Base(names[index])+"-missing-"+key, func(t *testing.T) {
				var copy map[string]json.RawMessage
				_ = json.Unmarshal(original, &copy)
				delete(copy, key)
				collectWrite(t, names[index], remoteJSON(t, copy))
				if _, e := loadRemoteTestFiles(in, names); e == nil {
					t.Fatal("accepted missing required field")
				}
			})
		}
		for _, bad := range [][]byte{append(append([]byte{}, original...), []byte(" {}")...), bytes.Replace(original, []byte(`"version":1`), []byte(`"version":null`), 1), bytes.Replace(original, []byte(`"version":1`), []byte(`"version":1,"version":1`), 1), bytes.Replace(original, []byte(`"version":1`), []byte(`"Version":1`), 1), bytes.Replace(original, []byte(`"contract":`), []byte(`"extra":false,"contract":`), 1), []byte(`{"contract":"\ud800"}`), bytes.Repeat([]byte(" "), MaxRemoteConfigBytes+1)} {
			collectWrite(t, names[index], bad)
			if _, e := loadRemoteTestFiles(in, names); e == nil {
				t.Fatal("accepted malformed closed input")
			}
		}
		collectWrite(t, names[index], original)
	}
	// A valid-looking ready record inside any protected root is never an input.
	for _, root := range collectRoots(in.Profile) {
		protected := filepath.Join(root, "selected-input.json")
		collectWrite(t, protected, []byte("must not read"))
		changed := append([]string{}, names...)
		changed[1] = protected
		if _, e := loadRemoteTestFiles(in, changed); !errors.Is(e, ErrFile) {
			t.Fatal(e)
		}
	}
	if e = os.Mkdir(in.Transport.WorkDir, 0700); e != nil {
		t.Fatal(e)
	}
	protected := filepath.Join(in.Transport.WorkDir, "receipt.json")
	collectWrite(t, protected, remoteJSON(t, in.WorkspaceReceipt))
	changed := append([]string{}, names...)
	changed[3] = protected
	if _, e = loadRemoteTestFiles(in, changed); !errors.Is(e, ErrFile) {
		t.Fatal(e)
	}
	if e = os.Chmod(names[1], 0666); e != nil {
		t.Fatal(e)
	}
	if _, e = loadRemoteTestFiles(in, names); !errors.Is(e, ErrFile) {
		t.Fatal(e)
	}
}

func TestRemotePhysicalAliasAndAbsentRoots(t *testing.T) {
	in, _, _, _ := remoteRetainedFixture(t)
	names := remoteInputFiles(t, in)
	// Offline loading allows missing source/recovery leaves with physical ancestors.
	in.Profile.SourceDir = filepath.Join(filepath.Dir(in.RecoveryRoot), "absent-source")
	// Rebuild correlated historical send evidence rather than laundering a digest.
	local, base := collectTestInputs()
	local.Profile = in.Profile
	local.LocalReady = in.LocalReady
	local.OperationID = in.OperationID
	local.RecoveryRoot = filepath.Join(filepath.Dir(in.RecoveryRoot), "absent-recovery")
	local.Collection.CaptureID = in.CaptureID
	in = remoteTestInputs(t, local, base, payload.RootRef{Path: in.Profile.OperationRoot, Identity: strings.Repeat("d", 64)})
	// The actual baseline is irrelevant to offline loading; use its original IDs
	// and historical policy digest, with no source existence assertion.
	names = remoteInputFiles(t, in)
	if _, e := loadRemoteTestFiles(in, names); e != nil {
		t.Fatal(e)
	}
	actual := filepath.Join(filepath.Dir(in.RecoveryRoot), "alias-target")
	if e := os.Mkdir(actual, 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.Symlink(actual, in.Profile.SourceDir); e != nil {
		t.Fatal(e)
	}
	// Malformed remaining files cannot mask the earlier physical-root refusal.
	collectWrite(t, names[1], []byte("not JSON"))
	if _, e := loadRemoteTestFiles(in, names); !errors.Is(e, ErrFile) {
		t.Fatal(e)
	}
}

func TestRemoteRetainedHandleClosedBeforePeer(t *testing.T) {
	in, _, d, _ := remoteRetainedFixture(t)
	open := d.local.openReady
	var held *payload.Retained
	d.local.openReady = func(ctx context.Context, p start.Profile, id string, r start.LocalResult, ack bool) (*start.ReadyInspection, error) {
		v, e := open(ctx, p, id, r, ack)
		if v != nil {
			held = v.Retained
		}
		return v, e
	}
	construct := d.newPeer
	d.newPeer = func(ctx context.Context, p start.Profile, c sshpeer.CollectConfig) (remotePeer, error) {
		if held == nil {
			t.Fatal("no retained baseline")
		}
		if e := held.ValidateExport(payload.ExportApproval{}); !errors.Is(e, payload.ErrExportState) {
			t.Fatalf("retained handle still live: %v", e)
		}
		return construct(ctx, p, c)
	}
	remoteReviewed(t, in, d)
}
