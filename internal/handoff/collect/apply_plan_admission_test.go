package collect

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"yggdrasil/internal/handoff/capture"
	"yggdrasil/internal/handoff/start"
)

// This deliberately nonexistent selection exercises the public gate without
// requiring fixture storage, Git, lifecycle state or native mutation support.
func applyOfflinePlan(t *testing.T) (ApplyInputs, ApplyPlan) {
	t.Helper()
	in, base := collectTestInputs()
	a := ApplyInputs{Profile: in.Profile, OperationID: in.OperationID, CaptureID: in.Collection.CaptureID, LocalReady: in.LocalReady, Policy: in.Policy, RecoveryRoot: in.RecoveryRoot, CollectResult: recoveryOpenSaved(t, in, base, "nil-review")}
	profile, _ := in.Profile.Digest()
	policy, _ := in.Policy.Digest(in.Profile)
	p := ApplyPlan{Contract: ApplyPlanContract, Version: 1, Disposition: "review_only", OperationID: a.OperationID, CaptureID: a.CaptureID, ProfileDigest: profile, PolicyDigest: policy, LocalReadyDigest: collectDigest(a.LocalReady), CollectResultDigest: collectDigest(a.CollectResult), Recovery: RecoveryRef{Path: a.CollectResult.Recovery.Directory, Identity: strings.Repeat("a", 64)}, Receipt: *a.CollectResult.Recovery, Checkout: start.CheckoutProof{RepoID: "fixture-repo", NamespaceID: collectTestWorkspace, CheckoutID: collectTestCheckout, CheckoutRef: "fixture-ref", Path: a.LocalReady.WorktreePath, Branch: "fixture", BaseCommit: strings.Repeat("a", 40)}, Source: capture.RootRef{Path: a.LocalReady.WorktreePath, Identity: "1:1"}, Steps: []ApplyStep{}, Bindings: []ApplyBinding{{Path: a.LocalReady.WorktreePath, State: "root", Identity: strings.Repeat("a", 64), Permissions: 0700}}, Directories: []string{}, JournalDirectory: filepath.Join(a.Profile.OperationRoot, "apply-"+a.OperationID), ModePolicy: applyModePolicy, ExecutionQualification: applyQualification, Warnings: []string{applyWarning}}
	var err error
	p.Digest, err = ApplyPlanDigest(p)
	if err != nil {
		t.Fatal(err)
	}
	return a, p
}

func TestApplyOfflinePublicGate(t *testing.T) {
	in, p := applyOfflinePlan(t)
	a := ApplyApproval{Confirmed: true, AcknowledgedLocalReady: true, AcknowledgedRecovery: true, Quiescent: true, PlanDigest: p.Digest}
	r, err := Apply(context.Background(), in, p, a)
	if !errors.Is(err, ErrApplyQualification) || r.Disposition != "qualification_blocked" || r.Source != "not_attempted" {
		t.Fatal(r, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Apply(ctx, in, p, a); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := Apply(nil, in, p, a); !errors.Is(err, ErrRequest) {
		t.Fatal(err)
	}
}

func TestApplyPlanEarlyArrayBoundsAndRequiredSlots(t *testing.T) {
	_, p := applyOfflinePlan(t)
	b, _ := json.Marshal(p)
	for _, malformed := range [][]byte{
		bytes.Replace(b, []byte(`"steps":[]`), []byte(`"steps":null`), 1),
		bytes.Replace(b, []byte(`"steps":[]`), []byte(`"steps":[],"steps":[]`), 1),
		bytes.Replace(b, []byte(`"version":1`), []byte(`"version":1.0`), 1),
		bytes.Replace(b, []byte(`"directories":[]`), []byte(`"directories":[`+strings.Repeat(`"a",`, 20000)+`"b"]`), 1),
	} {
		if _, err := DecodeApplyPlan(bytes.NewReader(malformed)); err == nil {
			t.Fatal("accepted malformed or unbounded shape")
		}
	}
}
