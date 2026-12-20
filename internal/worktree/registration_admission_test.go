//go:build linux || darwin

package worktree

import (
	"testing"

	"yggdrasil/internal/store"
)

func TestRegistrationHistoricalEncodingAndCrossKindAuthority(t *testing.T) {
	root, e, native := hostedStateFixture(t, false)
	l := reconciliationAcquire(t, root, e)
	r := retiredRegistration(t, l, native, false)
	for _, name := range []string{"version", "root_identity", "admin_identity", "admin_role", "main", "detached", "unconfigured"} {
		for _, change := range []string{"missing", "null", "case", "alias", "duplicate", "unknown"} {
			bad := hostedStateMutateJSON(t, hostedStateJSON(t, r), []string{"existing_registration"}, name, change)
			if _, err := decodeReceipt(l.owner.ns, r.OperationID, StateFile{Data: bad}); err == nil {
				t.Fatalf("malformed registration accepted: %s/%s", name, change)
			}
		}
	}
	for name, mutate := range map[string]func(*Receipt){
		"git":        func(r *Receipt) { r.Phases.Git.State = "succeeded" },
		"attachment": func(r *Receipt) { r.AttachmentConsent = &store.AttachmentConsent{} },
		"worker":     func(r *Receipt) { r.WorkerEpoch = hostedExecID },
		"hosted":     func(r *Receipt) { r.HostedOpen = &hostedOpenEvidence{Version: 1} },
		"settled":    func(r *Receipt) { r.SettledCreate = native.SettledCreate },
		"create":     func(r *Receipt) { r.Intent.Action = "create" },
	} {
		bad := hostedStateClone(t, r)
		mutate(&bad)
		if _, err := decodeReceipt(l.owner.ns, r.OperationID, StateFile{Data: hostedStateJSON(t, bad)}); err == nil {
			t.Fatalf("registration supplied cross-kind authority: %s", name)
		}
	}
	if hostedOpenParentReady(r) || !existingRegistrationReady(r) {
		t.Fatal("registration became native-create readiness")
	}
	// Codec-only variants are never published or used as physical authority.
	for _, kind := range []string{"main", "linked", "detached"} {
		variant := hostedStateClone(t, r)
		if kind != "main" {
			variant.ExistingRegistration.AdminRole, variant.ExistingRegistration.Main = "linked", false
		}
		if kind == "detached" {
			variant.Plan.Branch, variant.ExistingRegistration.Detached = "", true
		}
		hostedStateRehash(t, &variant)
		if _, err := decodeReceipt(l.owner.ns, variant.OperationID, StateFile{Data: hostedStateJSON(t, variant)}); err != nil {
			t.Fatal("historical registration codec lost checkout role", kind, err)
		}
	}
}
