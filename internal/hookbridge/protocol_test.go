package hookbridge_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"yggdrasil/internal/hookbridge"
	"yggdrasil/internal/store"
)

func protocolContext(t *testing.T, now time.Time) hookbridge.Context {
	t.Helper()
	common := filepath.Join(string(filepath.Separator), "source", ".git")
	data := filepath.Join(string(filepath.Separator), "private-data")
	id := "1:234"
	h := sha256.New()
	for _, s := range []string{common, id, data} {
		fmt.Fprintf(h, "%d:%s", len(s), s)
	}
	consent := store.AttachmentConsent{
		Version: 1, CommonIdentity: id, ScopeDigest: hex.EncodeToString(h.Sum(nil)),
		AncestorDigest: strings.Repeat("a", 64),
	}
	if err := store.ValidateConsentScope(consent, common, data, id); err != nil {
		t.Fatal("invalid test consent metadata:", err)
	}
	raw, err := json.Marshal(consent)
	if err != nil {
		t.Fatal(err)
	}
	return hookbridge.Context{
		Version: 1, Mode: "defer", CommonDir: common, CommonIdentity: id,
		DataRoot: data, Target: filepath.Join(string(filepath.Separator), "source"),
		BaseCommit: strings.Repeat("a", 40), OperationID: "12345678-1234-4234-8234-123456789abc",
		Nonce: "abcdef01-2345-4678-9abc-0123456789ab", DeadlineUnixMS: now.Add(time.Minute).UnixMilli(), Consent: raw,
	}
}

func protocolJSON(t *testing.T, value any) string {
	t.Helper()
	b, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestHookBridgeCapabilitiesClosedDescriptor(t *testing.T) {
	want := hookbridge.Descriptor{Version: 1, Mode: "defer", EnvKey: "YGGDRASIL_LIFECYCLE_ATTACHMENT_V1"}
	if hookbridge.Capabilities() != want {
		t.Fatal("unexpected protocol constants")
	}
	wire := protocolJSON(t, hookbridge.Capabilities())
	if wire != `{"version":1,"mode":"defer","env_key":"YGGDRASIL_LIFECYCLE_ATTACHMENT_V1"}` {
		t.Fatal("capabilities must contain exactly the three static fields")
	}
	if got, err := hookbridge.DecodeDescriptor([]byte(wire)); err != nil || got != want {
		t.Fatalf("descriptor round trip: %+v %v", got, err)
	}
	bad := map[string]string{
		"empty": "", "null": "null", "array": "[]", "missing": `{"version":1,"mode":"defer"}`,
		"duplicate":   strings.Replace(wire, `"version":1`, `"version":1,"version":1`, 1),
		"alias":       strings.Replace(wire, `"mode"`, `"Mode"`, 1),
		"extra-alias": strings.TrimSuffix(wire, "}") + `,"Mode":"defer"}`,
		"unknown":     strings.TrimSuffix(wire, "}") + `,"private":"payload"}`,
		"field-null":  strings.Replace(wire, `"version":1`, `"version":null`, 1),
		"overflow":    strings.Replace(wire, `"version":1`, `"version":99999999999999999999999`, 1),
		"version":     strings.Replace(wire, `"version":1`, `"version":2`, 1),
		"mode":        strings.Replace(wire, `"defer"`, `"attach"`, 1),
		"env":         strings.Replace(wire, hookbridge.EnvKey, "OTHER", 1),
		"trailing":    wire + `{}`, "oversize": wire + strings.Repeat(" ", hookbridge.MaxDescriptorBytes),
	}
	for name, input := range bad {
		t.Run(name, func(t *testing.T) {
			got, err := hookbridge.DecodeDescriptor([]byte(input))
			if err != hookbridge.ErrContext || got != (hookbridge.Descriptor{}) {
				t.Fatal("invalid descriptor must return only the fixed error and zero value")
			}
		})
	}
}

func TestHookBridgeContextRoundTrip(t *testing.T) {
	now := time.Unix(1800000000, 0)
	for _, width := range []int{40, 64} {
		t.Run(fmt.Sprint(width), func(t *testing.T) {
			want := protocolContext(t, now)
			want.BaseCommit = strings.Repeat("a", width)
			parent, cancel := context.WithDeadline(context.Background(), now.Add(90*time.Second))
			defer cancel()
			deadline, _ := parent.Deadline()
			want.DeadlineUnixMS = deadline.UnixMilli()
			encoded, err := hookbridge.Encode(want, now)
			if err != nil || strings.ContainsAny(encoded, "+/=") {
				t.Fatal("context must use unpadded URL-safe base64:", err)
			}
			raw, err := base64.RawURLEncoding.DecodeString(encoded)
			if err != nil || string(raw) != protocolJSON(t, want) {
				t.Fatal("encoded value is not RawURL JSON")
			}
			got, err := hookbridge.Decode(encoded, now)
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Fatal("context metadata did not round trip:", err)
			}
			var consent store.AttachmentConsent
			if err := json.Unmarshal(got.Consent, &consent); err != nil || store.ValidateConsentScope(consent, got.CommonDir, got.DataRoot, got.CommonIdentity) != nil {
				t.Fatal("round trip lost typed consent metadata")
			}
		})
	}
}

func TestHookBridgeContextRejectsLossyOrOpenJSON(t *testing.T) {
	now := time.Unix(1800000000, 0)
	wire := protocolJSON(t, protocolContext(t, now))
	bad := map[string]string{
		"empty-object": `{}`, "null": `null`, "malformed": `{`, "array": `[]`,
		"trailing": wire + `{}`, "duplicate": strings.Replace(wire, `"version":1`, `"version":1,"version":1`, 1),
		"unknown":           strings.TrimSuffix(wire, "}") + `,"secret":"never echo this"}`,
		"case":              strings.Replace(wire, `"mode"`, `"Mode"`, 1),
		"alias":             strings.TrimSuffix(wire, "}") + `,"Mode":"defer"}`,
		"overflow":          strings.Replace(wire, `"version":1`, `"version":99999999999999999999999`, 1),
		"invalid-utf8":      strings.Replace(wire, `"defer"`, "\"\xff\"", 1),
		"high-surrogate":    strings.Replace(wire, `"defer"`, `"\ud800"`, 1),
		"low-surrogate":     strings.Replace(wire, `"defer"`, `"\udfff"`, 1),
		"consent-duplicate": strings.Replace(wire, `"consent":{`, `"consent":{"version":1,`, 1),
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(wire), &fields); err != nil {
		t.Fatal(err)
	}
	for key := range fields {
		copy := make(map[string]json.RawMessage, len(fields))
		for k, v := range fields {
			copy[k] = v
		}
		copy[key] = json.RawMessage(`null`)
		bad["null-"+key] = protocolJSON(t, copy)
		delete(copy, key)
		bad["missing-"+key] = protocolJSON(t, copy)
	}
	for name, raw := range bad {
		t.Run(name, func(t *testing.T) {
			encoded := base64.RawURLEncoding.EncodeToString([]byte(raw))
			got, err := hookbridge.Decode(encoded, now)
			if err != hookbridge.ErrContext || err.Error() != "controlled hook context refused" || !reflect.DeepEqual(got, hookbridge.Context{}) {
				t.Fatal("invalid JSON must return only the fixed error and zero context")
			}
		})
	}
	for _, encoded := range []string{"", "not base64!", "e30=", "_-", strings.Repeat("a", hookbridge.MaxEnvBytes+1)} {
		if got, err := hookbridge.Decode(encoded, now); err != hookbridge.ErrContext || !reflect.DeepEqual(got, hookbridge.Context{}) {
			t.Fatal("invalid encoded input must return only the fixed error and zero context")
		}
	}
}

func TestHookBridgeContextValidationAndBounds(t *testing.T) {
	now := time.Unix(1800000000, 0)
	bad := map[string]func(*hookbridge.Context){
		"version":          func(c *hookbridge.Context) { c.Version++ },
		"mode":             func(c *hookbridge.Context) { c.Mode = "attach" },
		"relative":         func(c *hookbridge.Context) { c.Target = "relative" },
		"unclean":          func(c *hookbridge.Context) { c.Target += "/../other" },
		"nul":              func(c *hookbridge.Context) { c.Target += "\x00" },
		"utf8":             func(c *hookbridge.Context) { c.CommonIdentity = "\xff" },
		"identity-empty":   func(c *hookbridge.Context) { c.CommonIdentity = "" },
		"identity-limit":   func(c *hookbridge.Context) { c.CommonIdentity = strings.Repeat("x", 257) },
		"operation":        func(c *hookbridge.Context) { c.OperationID = "not-a-uuid" },
		"nonce":            func(c *hookbridge.Context) { c.Nonce = strings.ToUpper(c.Nonce) },
		"commit-short":     func(c *hookbridge.Context) { c.BaseCommit = "abc" },
		"commit-nonhex":    func(c *hookbridge.Context) { c.BaseCommit = strings.Repeat("g", 40) },
		"commit-uppercase": func(c *hookbridge.Context) { c.BaseCommit = strings.Repeat("A", 40) },
		"expired":          func(c *hookbridge.Context) { c.DeadlineUnixMS = now.Add(-time.Second).UnixMilli() },
		"deadline-now":     func(c *hookbridge.Context) { c.DeadlineUnixMS = now.UnixMilli() },
		"future":           func(c *hookbridge.Context) { c.DeadlineUnixMS = now.Add(120*time.Second).UnixMilli() + 1 },
		"consent-empty":    func(c *hookbridge.Context) { c.Consent = nil },
		"consent-array":    func(c *hookbridge.Context) { c.Consent = json.RawMessage(`[]`) },
		"consent-null":     func(c *hookbridge.Context) { c.Consent = json.RawMessage(`null`) },
		"common-4k+1":      func(c *hookbridge.Context) { c.CommonDir = "/" + strings.Repeat("a", 4096) },
		"data-4k+1":        func(c *hookbridge.Context) { c.DataRoot = "/" + strings.Repeat("a", 4096) },
		"target-4k+1":      func(c *hookbridge.Context) { c.Target = "/" + strings.Repeat("a", 4096) },
		"encoded-limit": func(c *hookbridge.Context) {
			c.CommonDir, c.DataRoot, c.Target = "/"+strings.Repeat("a", 4095), "/"+strings.Repeat("b", 4095), "/"+strings.Repeat("c", 4095)
		},
	}
	for name, mutate := range bad {
		t.Run(name, func(t *testing.T) {
			c := protocolContext(t, now)
			mutate(&c)
			if encoded, err := hookbridge.Encode(c, now); err != hookbridge.ErrContext || encoded != "" {
				t.Fatal("invalid typed context must return only the fixed error and empty encoding")
			}
			// Marshal may repair invalid typed UTF-8; the raw-wire case is covered separately.
			if name == "utf8" {
				return
			}
			encoded := base64.RawURLEncoding.EncodeToString([]byte(protocolJSON(t, c)))
			if got, err := hookbridge.Decode(encoded, now); err != hookbridge.ErrContext || !reflect.DeepEqual(got, hookbridge.Context{}) {
				t.Fatal("invalid wire context must return only the fixed error and zero context")
			}
		})
	}
	for _, field := range []string{"common", "data", "target"} {
		c := protocolContext(t, now)
		p := "/" + strings.Repeat("a", 4095)
		switch field {
		case "common":
			c.CommonDir = p
		case "data":
			c.DataRoot = p
		case "target":
			c.Target = p
		}
		c.DeadlineUnixMS = now.Add(120 * time.Second).UnixMilli()
		if encoded, err := hookbridge.Encode(c, now); err != nil || len(encoded) > hookbridge.MaxEnvBytes {
			t.Fatal("4 KiB field and maximum deadline must fit:", err)
		}
	}
}

func TestHookBridgeScrubEveryCopyAndCaseAlias(t *testing.T) {
	env := []string{"KEEP=first", hookbridge.EnvKey + "=one", strings.ToLower(hookbridge.EnvKey) + "=two", hookbridge.EnvKey + "=", hookbridge.EnvKey, "X_" + hookbridge.EnvKey + "=keep", hookbridge.EnvKey + "_X=keep", "OTHER=value=with=equals", "KEEP=last"}
	before := append([]string(nil), env...)
	want := []string{env[0], env[5], env[6], env[7], env[8]}
	if got := hookbridge.Scrub(env); !reflect.DeepEqual(got, want) || !reflect.DeepEqual(env, before) {
		t.Fatal("scrub must remove all exact/case aliases without mutating input or unrelated entries")
	}
}

func TestHookBridgeContextEncodedSizeBoundary(t *testing.T) {
	now := time.Unix(1800000000, 0)
	c := protocolContext(t, now)
	c.CommonDir = "/" + strings.Repeat("a", 4095)
	c.DataRoot = "/" + strings.Repeat("b", 4095)
	c.Target = "/"
	padding := hookbridge.MaxEnvBytes*3/4 - len(protocolJSON(t, c))
	if padding < 0 || padding+1 > 4096 {
		t.Fatal("test cannot reach encoded boundary within path field limits")
	}
	c.Target += strings.Repeat("c", padding)
	encoded, err := hookbridge.Encode(c, now)
	if err != nil || len(encoded) != hookbridge.MaxEnvBytes {
		t.Fatal("exactly 16 KiB of encoded metadata must fit:", err)
	}
	if _, err := hookbridge.Decode(encoded, now); err != nil {
		t.Fatal("exact encoded limit did not decode:", err)
	}
	c.Target += "c"
	if encoded, err := hookbridge.Encode(c, now); err != hookbridge.ErrContext || encoded != "" {
		t.Fatal("encoded size, not just individual field size, must be bounded")
	}
}

func TestHookBridgeCarryIsProcessLocalMetadata(t *testing.T) {
	t.Setenv(hookbridge.EnvKey, "inherited-value")
	parent, cancel := context.WithCancel(context.Background())
	defer cancel()
	carried := hookbridge.Carry(parent, "opaque-correlation-metadata")
	if hookbridge.Carried(parent) != "" || hookbridge.Carried(context.Background()) != "" || hookbridge.Carried(carried) != "opaque-correlation-metadata" {
		t.Fatal("carried metadata must remain confined to derived contexts")
	}
	if hookbridge.Carried(hookbridge.Carry(carried, "replacement")) != "replacement" || hookbridge.Carried(carried) != "opaque-correlation-metadata" {
		t.Fatal("derived replacement changed its parent")
	}
	if os.Getenv(hookbridge.EnvKey) != "inherited-value" {
		t.Fatal("process-local carry must not export or change the environment")
	}
	cancel()
	if carried.Err() != context.Canceled {
		t.Fatal("carry lost parent cancellation")
	}
}
