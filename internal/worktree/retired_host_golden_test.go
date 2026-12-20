//go:build linux || darwin

package worktree

import "testing"

func TestRetiredLegacyIntentBytesAndHashesRemainStable(t *testing.T) {
	// Fixed wire bytes and independently calculated SHA-256(JSON([wire])) values.
	// These synthetic absolute paths are codec inputs, never filesystem fixtures.
	for _, tc := range []struct {
		name string
		wire string
		hash string
	}{
		{
			name: "create-presentation",
			wire: `{"action":"create","source_dir":"/legacy/repo","params":{"branch_mode":"new","branch":"legacy-topic","path":"/legacy/checkouts/topic","presentation":{"adapter_id":"legacy","endpoint_id":"local","host_instance":"incarnation-1","mode":"create"}},"data_root":"/legacy/data","state_root":"/legacy/state"}`,
			hash: "c87472dec2de2ea35e2d76b173a25df38e75697f3742437b8334dfa551120129",
		},
		{
			name: "host-public-choices",
			wire: `{"action":"hosted_open","source_dir":"/legacy/repo","params":{"version":1,"parent_operation_id":"11111111-1111-4111-8111-111111111111","parent_intent_digest":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","parent_plan_digest":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","consent_digest":"cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc","registry_id":"22222222-2222-4222-8222-222222222222","checkout_id":"33333333-3333-4333-8333-333333333333","checkout_ref":"dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd","destination":{"adapter_id":"legacy","endpoint_id":"local","host_instance":"incarnation-1"},"mode":"create","public":{"action":"open","params":{"path":"/legacy/checkouts/topic","presentation":{"adapter_id":"legacy","endpoint_id":"local","host_instance":"incarnation-1","mode":"create"}}}},"data_root":"/legacy/data","state_root":"/legacy/state"}`,
			hash: "6fc82a9dffaf4dc4e94d6db83729485cf279c012cca457c977c78b3cdd5d8d3c",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var original OriginalIntent
			if err := strictJSON([]byte(tc.wire), &original); err != nil {
				t.Fatal("fixed legacy intent no longer decodes", err)
			}
			canonical, hash, err := canonicalIntent(original)
			if err != nil || hash != tc.hash || string(canonical.Params) != string(original.Params) {
				t.Fatalf("legacy params/hash changed: hash=%s params=%s err=%v", hash, canonical.Params, err)
			}
			encoded, err := marshalState(canonical)
			if err != nil || string(encoded) != tc.wire {
				t.Fatalf("legacy canonical intent bytes changed: %s err=%v", encoded, err)
			}
		})
	}
}
