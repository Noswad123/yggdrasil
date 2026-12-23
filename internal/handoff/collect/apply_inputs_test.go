//go:build linux || darwin

package collect

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestApplyLoadInputsExplicitExternalFiles(t *testing.T) {
	in, _, _ := applyEngineFixture(t, "")
	root := filepath.Dir(in.RecoveryRoot)
	names := []string{filepath.Join(root, "profile.json"), filepath.Join(root, "ready.json"), filepath.Join(root, "policy.json"), filepath.Join(root, "collect.json")}
	profile, _ := json.Marshal(in.Profile)
	ready, _ := json.Marshal(map[string]any{"contract": "ygg.handoff.cli.v1", "version": 1, "disposition": "local_ready", "warning": "fixture evidence", "plan": nil, "local_start": in.LocalReady, "error": nil})
	policy, _ := json.Marshal(in.Policy)
	collect := recoveryOpenEnvelope(t, in.CollectResult, false, "local_unknown")
	for i, b := range [][]byte{profile, ready, policy, collect} {
		collectWrite(t, names[i], b)
	}
	if _, err := LoadApplyInputs(names[0], in.Profile.Remote.SSHHost, in.OperationID, in.CaptureID, names[1], names[2], in.RecoveryRoot, names[3]); err != nil {
		t.Fatal("valid external selection", err)
	}
	// Invalid selections and unsafe files must fail before any protected read.
	if _, err := LoadApplyInputs(names[0], "", in.OperationID, in.CaptureID, names[1], names[2], in.RecoveryRoot, names[3]); err == nil {
		t.Fatal("implicit machine accepted")
	}
	if err := os.Chmod(names[2], 0666); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadApplyInputs(names[0], in.Profile.Remote.SSHHost, in.OperationID, in.CaptureID, names[1], names[2], in.RecoveryRoot, names[3]); !errors.Is(err, ErrFile) {
		t.Fatal("world writable policy accepted", err)
	}
}

func TestApplyCurrentPolicyRevocationBeforeSource(t *testing.T) {
	in, d, _ := applyEngineFixture(t, "")
	in.Policy.Revision++
	in.Policy.Paths = []string{"m.txt"}
	d.review.collect.discover = nil
	p, err := reviewApply(context.Background(), in, true, true, true, d.review)
	if !errors.Is(err, ErrPolicy) || p.Contract != "" {
		t.Fatal(p, err)
	}
}
