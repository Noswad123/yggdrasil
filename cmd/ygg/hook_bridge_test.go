//go:build linux || darwin

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"yggdrasil/internal/hookbridge"
	"yggdrasil/internal/store"
	"yggdrasil/internal/worktree"
)

const bridgeRefusal = "ygg: controlled hook handling refused; no automatic attachment attempted\n"

// Only owned fixture trees are traversed; symlinks are recorded, never followed.
// This covers private config/index, source indexes/excludes and worktree metadata.
func bridgeFixtureMetadata(t *testing.T, base string) map[string]string {
	t.Helper()
	result := map[string]string{}
	err := filepath.WalkDir(base, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		value := fmt.Sprint(info.Mode())
		switch {
		case info.Mode()&os.ModeSymlink != 0:
			link, err := os.Readlink(path)
			if err != nil {
				return err
			}
			value += ":" + link
		case info.Mode().IsRegular():
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			value += fmt.Sprintf(":%x", sha256.Sum256(data))
		}
		result[path] = value
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func bridgeFixture(t *testing.T, state string) (base, repo, target, data string, control hookbridge.Context) {
	t.Helper()
	base, repo, data = cliFixture(t)
	var err error
	data, err = worktree.CanonicalPath(data)
	if err != nil {
		t.Fatal(err)
	}
	target = repo
	if state != "absent" {
		m, err := store.New(repo, data)
		if err != nil {
			t.Fatal(err)
		}
		if err = m.Init(); err != nil {
			t.Fatal(err)
		}
		if state == "mapping" {
			writeFile(t, filepath.Join(repo, ".env.bridge-fixture"), "OWNED_TEST_VALUE=never-print\n")
			if err = m.Track(".env.bridge-fixture"); err != nil {
				t.Fatal(err)
			}
			// Track already linked the main checkout. Use an unattached owned target,
			// registered before consent capture, to detect accidental attachment.
			target = filepath.Join(base, "unattached target")
			testGit(t, repo, "worktree", "add", "--detach", target, "HEAD")
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	snapshot, err := worktree.Discover(ctx, target)
	if err != nil {
		t.Fatal(err)
	}
	common, err := worktree.CanonicalPath(testGit(t, repo, "rev-parse", "--path-format=absolute", "--git-common-dir"))
	if err != nil || common != snapshot.Repository.CommonDir {
		t.Fatal("fixture common directory does not match discovery:", err)
	}
	id, err := worktree.PathIdentity(common)
	if err != nil {
		t.Fatal(err)
	}
	consent, err := store.CaptureAttachmentConsent(ctx, repo, data)
	if err != nil {
		t.Fatal(err)
	}
	if consent.Initialized != (state != "absent") || (state == "mapping" && consent.MappingCount != 1) {
		t.Fatal("unexpected fixture consent metadata")
	}
	raw, err := json.Marshal(consent)
	if err != nil {
		t.Fatal(err)
	}
	deadline, _ := ctx.Deadline()
	control = hookbridge.Context{
		Version: hookbridge.Version, Mode: hookbridge.Mode, CommonDir: common, CommonIdentity: id,
		DataRoot: data, Target: snapshot.Repository.SourceDir, BaseCommit: testGit(t, target, "rev-parse", "HEAD"),
		OperationID: "12345678-1234-4234-8234-123456789abc", Nonce: "abcdef01-2345-4678-9abc-0123456789ab",
		DeadlineUnixMS: deadline.UnixMilli(), Consent: raw,
	}
	return
}

func bridgeWire(t *testing.T, control hookbridge.Context) string {
	t.Helper()
	raw, err := json.Marshal(control)
	if err != nil {
		t.Fatal(err)
	}
	return base64.RawURLEncoding.EncodeToString(raw)
}

func bridgeArgs(control hookbridge.Context, old string) []string {
	return []string{"--common-dir", control.CommonDir, old, control.BaseCommit, "1"}
}

func assertBridgeUnchanged(t *testing.T, base, target string, before map[string]string) {
	t.Helper()
	if !reflect.DeepEqual(bridgeFixtureMetadata(t, base), before) {
		t.Fatal("controlled handler changed owned private/source metadata, contents, or links")
	}
	if _, err := os.Lstat(filepath.Join(target, ".env.bridge-fixture")); !os.IsNotExist(err) {
		t.Fatal("controlled handler created a private attachment or target fixture was not absent")
	}
}

func TestHookBridgeCapabilitiesStaticWithoutRepositoryOrDataRoot(t *testing.T) {
	base := t.TempDir()
	t.Setenv("PATH", "")
	t.Setenv("XDG_DATA_HOME", "relative-invalid-default")
	t.Setenv(hookbridge.EnvKey, "malformed-context-must-not-be-read")
	before := bridgeFixtureMetadata(t, base)
	for _, dir := range []string{base, filepath.Join(base, "missing cwd")} {
		var out, stderr bytes.Buffer
		code := run([]string{"-C", dir, "--data-root", "relative-data-root", "hook-bridge", "capabilities", "--json"}, &out, &stderr)
		if code != 0 || stderr.Len() != 0 || out.String() != "{\"version\":1,\"mode\":\"defer\",\"env_key\":\"YGGDRASIL_LIFECYCLE_ATTACHMENT_V1\"}\n" {
			t.Fatalf("capabilities must be static and source/data-root free: exit=%d stdout=%q stderr=%q", code, out.String(), stderr.String())
		}
	}
	if !reflect.DeepEqual(bridgeFixtureMetadata(t, base), before) {
		t.Fatal("capability query changed the fixture filesystem")
	}
}

func TestHookBridgeDefersWithoutAttachmentOrPrivateMutation(t *testing.T) {
	for _, state := range []string{"absent", "initialized", "mapping"} {
		t.Run(state, func(t *testing.T) {
			base, _, target, data, control := bridgeFixture(t, state)
			encoded, err := hookbridge.Encode(control, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv(hookbridge.EnvKey, encoded)
			before := bridgeFixtureMetadata(t, base)
			for _, old := range []string{strings.Repeat("0", 40), strings.Repeat("0", 64), strings.Repeat("a", 40), strings.Repeat("b", 64)} {
				for _, route := range []string{"hook-bridge", "hook-post-checkout"} {
					var out, stderr bytes.Buffer
					args := []string{"-C", target, "--data-root", data, route}
					if route == "hook-bridge" {
						args = append(args, "defer")
					}
					args = append(args, bridgeArgs(control, old)...)
					if code := run(args, &out, &stderr); code != 0 || out.Len() != 0 || stderr.Len() != 0 {
						t.Fatalf("valid %s deferral: exit=%d stdout=%q stderr=%q", route, code, out.String(), stderr.String())
					}
					assertBridgeUnchanged(t, base, target, before)
				}
			}
		})
	}
}

func TestHookBridgeRefusesInvalidContextWithoutMutation(t *testing.T) {
	base, repo, target, data, original := bridgeFixture(t, "mapping")
	testGit(t, repo, "commit", "--allow-empty", "-m", "Different checkout HEAD")
	foreignBase := testGit(t, repo, "rev-parse", "HEAD")
	if foreignBase == original.BaseCommit {
		t.Fatal("foreign base fixture must differ from the target HEAD")
	}
	nested := filepath.Join(target, "nested")
	if err := os.Mkdir(nested, 0700); err != nil {
		t.Fatal(err)
	}
	tests := []string{
		"absent", "empty", "malformed", "duplicate", "unknown", "case-alias", "null",
		"context-data-root", "argument-data-root", "relative-data-root", "default-data-root",
		"argument-common-dir", "context-common-dir", "common-identity", "different-target", "nested-target",
		"foreign-base", "expired", "future-deadline", "consent-unknown", "consent-duplicate", "consent-case", "consent-null", "consent-scope", "private-config-not-consent",
	}
	for _, name := range tests {
		t.Run(name, func(t *testing.T) {
			control := original
			dir, root, common := target, data, control.CommonDir
			switch name {
			case "context-data-root":
				control.DataRoot += "-other"
			case "argument-data-root":
				root += "-other"
			case "relative-data-root":
				root = "relative"
			case "default-data-root":
				root = ""
				t.Setenv("XDG_DATA_HOME", "invalid-relative-root")
			case "argument-common-dir":
				common += "-other"
			case "context-common-dir":
				control.CommonDir += "-other"
				common = control.CommonDir
			case "common-identity":
				control.CommonIdentity += "-other"
			case "different-target":
				dir = repo
			case "nested-target":
				dir = nested
				control.Target = nested
			case "foreign-base":
				control.BaseCommit = foreignBase
			case "expired":
				control.DeadlineUnixMS = time.Now().Add(-time.Minute).UnixMilli()
			case "future-deadline":
				control.DeadlineUnixMS = time.Now().Add(10 * time.Minute).UnixMilli()
			case "consent-unknown":
				control.Consent = append([]byte(`{"private_payload":"never-print",`), control.Consent[1:]...)
			case "consent-duplicate":
				control.Consent = append([]byte(`{"version":1,`), control.Consent[1:]...)
			case "consent-case":
				control.Consent = bytes.Replace(control.Consent, []byte(`"version"`), []byte(`"Version"`), 1)
			case "consent-null":
				control.Consent = bytes.Replace(control.Consent, []byte(`"version":1`), []byte(`"version":null`), 1)
			case "consent-scope":
				control.Consent = bytes.Replace(control.Consent, []byte(`"version":1`), []byte(`"version":2`), 1)
			case "private-config-not-consent":
				control.Consent = json.RawMessage(`{"version":2,"source_common_dir":"/fixture","mappings":[]}`)
			}
			encoded := bridgeWire(t, control)
			switch name {
			case "empty":
				encoded = ""
			case "malformed":
				encoded = "never-print-this-malformed-payload"
			case "duplicate", "unknown", "case-alias", "null":
				raw, err := base64.RawURLEncoding.DecodeString(encoded)
				if err != nil {
					t.Fatal(err)
				}
				switch name {
				case "duplicate":
					raw = bytes.Replace(raw, []byte(`"version":1`), []byte(`"version":1,"version":1`), 1)
				case "unknown":
					raw = append([]byte(`{"payload":"never-print",`), raw[1:]...)
				case "case-alias":
					raw = append([]byte(`{"Mode":"defer",`), raw[1:]...)
				case "null":
					raw = bytes.Replace(raw, []byte(`"mode":"defer"`), []byte(`"mode":null`), 1)
				}
				encoded = base64.RawURLEncoding.EncodeToString(raw)
			}
			t.Setenv(hookbridge.EnvKey, encoded)
			if name == "absent" {
				if err := os.Unsetenv(hookbridge.EnvKey); err != nil {
					t.Fatal(err)
				}
			}
			before := bridgeFixtureMetadata(t, base)
			var out, stderr bytes.Buffer
			args := []string{"-C", dir, "--data-root", root, "hook-bridge", "defer", "--common-dir", common, strings.Repeat("0", 40), control.BaseCommit, "1"}
			if code := run(args, &out, &stderr); code != 1 || out.Len() != 0 || stderr.String() != bridgeRefusal {
				t.Fatalf("refusal must be fixed and payload-free: exit=%d stdout=%q stderr=%q", code, out.String(), stderr.String())
			}
			assertBridgeUnchanged(t, base, target, before)
		})
	}
}

func TestHookBridgeRejectsInvalidPostCheckoutArguments(t *testing.T) {
	base, _, target, data, control := bridgeFixture(t, "absent")
	t.Setenv(hookbridge.EnvKey, bridgeWire(t, control))
	before := bridgeFixtureMetadata(t, base)
	cases := map[string][]string{
		"missing": nil, "short": {strings.Repeat("0", 40), control.BaseCommit},
		"extra":         {strings.Repeat("0", 40), control.BaseCommit, "1", "extra"},
		"file-checkout": {strings.Repeat("0", 40), control.BaseCommit, "0"},
		"flag":          {strings.Repeat("0", 40), control.BaseCommit, "2"},
		"new-commit":    {strings.Repeat("0", 40), strings.Repeat("f", 40), "1"},
	}
	for _, old := range []string{"", "old", strings.Repeat("a", 39), strings.Repeat("a", 41), strings.Repeat("a", 63), strings.Repeat("a", 65), strings.Repeat("g", 40), strings.Repeat("a", 39) + "\n"} {
		cases["old-"+fmt.Sprintf("%q", old)] = []string{old, control.BaseCommit, "1"}
	}
	for name, positional := range cases {
		t.Run(name, func(t *testing.T) {
			var out, stderr bytes.Buffer
			args := append([]string{"defer", "--common-dir", control.CommonDir}, positional...)
			if code := runHookBridge(args, target, data, &out, &stderr); code != 1 || out.Len() != 0 || stderr.String() != bridgeRefusal {
				t.Fatalf("invalid hook arguments must be refused: exit=%d stdout=%q stderr=%q", code, out.String(), stderr.String())
			}
			assertBridgeUnchanged(t, base, target, before)
		})
	}
}

func TestPostCheckoutPresentContextNeverFallsBackToLegacy(t *testing.T) {
	base, _, target, data, control := bridgeFixture(t, "mapping")
	for _, encoded := range []string{"", "never-print-malformed-context"} {
		for _, root := range []string{data, ""} {
			t.Run(fmt.Sprintf("empty=%t/default-root=%t", encoded == "", root == ""), func(t *testing.T) {
				t.Setenv(hookbridge.EnvKey, encoded)
				t.Setenv("XDG_DATA_HOME", "relative-invalid-default")
				before := bridgeFixtureMetadata(t, base)
				var out, stderr bytes.Buffer
				args := append([]string{"-C", target, "--data-root", root, "hook-post-checkout"}, bridgeArgs(control, strings.Repeat("0", 40))...)
				if code := run(args, &out, &stderr); code != 0 || out.Len() != 0 || stderr.String() != bridgeRefusal {
					t.Fatalf("presence must intercept before legacy manager/default root: exit=%d stdout=%q stderr=%q", code, out.String(), stderr.String())
				}
				assertBridgeUnchanged(t, base, target, before)
			})
		}
	}
}

func TestPostCheckoutAbsentContextRetainsLegacyAttachment(t *testing.T) {
	_, _, target, data, control := bridgeFixture(t, "mapping")
	t.Setenv(hookbridge.EnvKey, "restore-inherited-value-on-cleanup")
	if err := os.Unsetenv(hookbridge.EnvKey); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(target, ".env.bridge-fixture")); !os.IsNotExist(err) {
		t.Fatal("legacy target must start unattached")
	}
	var stderr bytes.Buffer
	if code := runPostCheckout(bridgeArgs(control, strings.Repeat("0", 40)), target, data, &stderr); code != 0 || stderr.Len() != 0 {
		t.Fatalf("ordinary legacy attachment: exit=%d stderr=%q", code, stderr.String())
	}
	link := filepath.Join(target, ".env.bridge-fixture")
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatal("absent context no longer follows ordinary legacy attachment")
	}
	assertContents(t, link, "OWNED_TEST_VALUE=never-print\n")
}
