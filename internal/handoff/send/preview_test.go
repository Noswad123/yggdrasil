//go:build linux || darwin

package send

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/coordinator"
	"yggdrasil/internal/handoff/sshpeer"
	"yggdrasil/internal/handoff/start"
)

func TestPreviewOfflineDeterministicAndOwned(t *testing.T) {
	// Deliberately nonexistent artifacts/home/source/retained paths. Success
	// would be impossible if the public default path opened ready or a peer.
	in := testInputs("/send-offline-no-artifacts-" + testOperation)
	in.Profile.Policy.Excluded = []string{"private"}
	v, err := Preview(in)
	if err != nil {
		t.Fatal(err)
	}
	if v.Disposition != "offline_preview" || v.ExecutionQualification != "blocked_native_qualification" || v.Files != 1 || v.Bytes != 0 ||
		v.OperationID != in.OperationID || v.AttemptID != in.AttemptID || !reflect.DeepEqual(v.Transport, in.Transport) || !reflect.DeepEqual(v.Remote, in.Profile.Remote) {
		t.Fatal("offline disclosure changed", v)
	}
	if v.Digest != testReviewHash(t, v) || v.ConfigDigest != testSHA(testJSON(t, in.Transport)) || v.LocalReadyDigest != testSHA(testJSON(t, in.LocalReady)) {
		t.Fatal("canonical digest mismatch")
	}
	if err := validateIntent(v); err != nil {
		t.Fatal(err)
	}
	again, err := Preview(in)
	if err != nil || !reflect.DeepEqual(v, again) {
		t.Fatal("preview is not deterministic", err)
	}
	snap := SnapshotInputs(in)
	in.Profile.Policy.Paths[0] = "changed.txt"
	in.Profile.Policy.Excluded[0] = "changed-exclusion"
	in.LocalReady.PayloadReceipt.Bytes = 1
	if v.Paths[0] != "synthetic.txt" || v.LocalReady.PayloadReceipt.Bytes != 0 || snap.Profile.Policy.Paths[0] != "synthetic.txt" || snap.Profile.Policy.Excluded[0] != "private" || snap.LocalReady.PayloadReceipt.Bytes != 0 {
		t.Fatal("preview or snapshot aliases caller")
	}
	v.Paths[0] = "also-changed.txt"
	if again.Paths[0] != "synthetic.txt" {
		t.Fatal("previews alias each other")
	}
}

func TestConfigPureClosedSelectionAndSSHMapping(t *testing.T) {
	in := testInputs("/send-offline-selection")
	c := in.Transport
	want := sshpeer.Config{SSHPath: c.SSHPath, SSHDigest: c.SSHDigest, RemoteHelperPath: c.RemoteHelperPath, RemoteHelperDigest: c.RemoteHelperDigest, WorkDir: c.WorkDir, HomeDir: c.HomeDir, AuthSocket: c.AuthSocket}
	if c.SSHConfig() != want || c.Validate(in.Profile) != nil {
		t.Fatal("transport mapping changed")
	}
	for _, home := range []string{in.Transport.HomeDir, "/"} {
		c := c
		c.HomeDir = home
		if err := c.Validate(in.Profile); err != nil {
			t.Fatal("home ancestor was incorrectly made disjoint", err)
		}
	}
	p := in.Profile
	p.Remote.Root = c.WorkDir
	if err := c.Validate(p); err != nil {
		t.Fatal("remote root compared in local namespace", err)
	}
	for name, change := range map[string]func(*Config){
		"contract": func(c *Config) { c.Contract = "other" }, "version": func(c *Config) { c.Version = 2 },
		"machine": func(c *Config) { c.Machine = "unselected" }, "machine-case": func(c *Config) { c.Machine = strings.ToUpper(c.Machine) },
		"option": func(c *Config) { c.Machine = "-Fbad" }, "command": func(c *Config) { c.Machine = "host;exec" },
		"user-host": func(c *Config) { c.Machine = "user@host" }, "digest": func(c *Config) { c.SSHDigest = "bad" },
		"uppercase-digest": func(c *Config) { c.SSHDigest = strings.Repeat("A", 64) }, "helper-digest": func(c *Config) { c.RemoteHelperDigest = "" },
		"same-work-journal": func(c *Config) { c.JournalRoot = c.WorkDir }, "nested-work-journal": func(c *Config) { c.WorkDir = c.JournalRoot + "/nested" },
	} {
		t.Run(name, func(t *testing.T) {
			bad := c
			change(&bad)
			if !errors.Is(bad.Validate(in.Profile), ErrConfig) {
				t.Fatal("unsafe config accepted")
			}
		})
	}
	for _, field := range []string{"SSHPath", "RemoteHelperPath", "WorkDir", "HomeDir", "AuthSocket", "JournalRoot"} {
		for name, value := range map[string]string{"empty": "", "relative": "relative", "unclean": "/a/../b", "trailing": "/a/", "backslash": "/a\\b", "control": "/a\nb", "format": "/a\u200bb", "utf8": "/a\xff", "bound": "/" + strings.Repeat("x", 4096)} {
			if field == "AuthSocket" && value == "" {
				continue
			}
			t.Run(field+"/"+name, func(t *testing.T) {
				bad := c
				reflect.ValueOf(&bad).Elem().FieldByName(field).SetString(value)
				if bad.Validate(in.Profile) == nil {
					t.Fatal("unsafe path accepted")
				}
			})
		}
		if field != "HomeDir" {
			t.Run(field+"/root", func(t *testing.T) {
				bad := c
				reflect.ValueOf(&bad).Elem().FieldByName(field).SetString("/")
				if bad.Validate(in.Profile) == nil {
					t.Fatal("root accepted")
				}
			})
		}
	}
	for _, root := range profileRoots(in.Profile) {
		for _, field := range []string{"WorkDir", "JournalRoot"} {
			for _, value := range []string{root, root + "/child", filepath.Dir(root), strings.ToUpper(root) + "/child"} {
				t.Run(field+value, func(t *testing.T) {
					bad := c
					reflect.ValueOf(&bad).Elem().FieldByName(field).SetString(value)
					if bad.Validate(in.Profile) == nil {
						t.Fatal("protected root overlap accepted")
					}
				})
			}
		}
	}
	p = in.Profile
	p.SourceDir = "/synthetic/Caf\u00e9"
	c = in.Transport
	c.WorkDir = "/synthetic/Cafe\u0301/child"
	if c.Validate(p) == nil {
		t.Fatal("Unicode-normalized alias escaped overlap check")
	}
}

func TestPreviewRejectsUncertainReadyAndInvalidAttempts(t *testing.T) {
	for name, change := range map[string]func(*Inputs){
		"attempt-missing": func(i *Inputs) { i.AttemptID = "" }, "attempt-invalid": func(i *Inputs) { i.AttemptID = "not-uuid" },
		"attempt-operation": func(i *Inputs) { i.AttemptID = i.OperationID }, "operation": func(i *Inputs) { i.OperationID = "bad" },
		"unknown": func(i *Inputs) { i.LocalReady.Disposition = "unknown" }, "historical": func(i *Inputs) { i.LocalReady.LifecycleHistorical = true },
		"git-uncertain": func(i *Inputs) { i.LocalReady.Git = "unknown" }, "payload-uncertain": func(i *Inputs) { i.LocalReady.Payload = "unknown" },
		"lifecycle-uncertain": func(i *Inputs) { i.LocalReady.LifecycleDisposition = "unknown" }, "lifecycle-error": func(i *Inputs) { i.LocalReady.LifecycleErrorCode = "uncertain" },
		"receipt-missing": func(i *Inputs) { i.LocalReady.PayloadReceipt = nil }, "receipt-digest": func(i *Inputs) { i.LocalReady.PayloadReceipt.ManifestDigest = "" },
		"receipt-count": func(i *Inputs) { i.LocalReady.PayloadReceipt.Files++ }, "receipt-bytes": func(i *Inputs) { i.LocalReady.PayloadReceipt.Bytes = -1 },
		"operation-path": func(i *Inputs) { i.LocalReady.OperationPath += "-changed" }, "worktree-path": func(i *Inputs) { i.LocalReady.WorktreePath += "-changed" },
		"payload-path": func(i *Inputs) { i.LocalReady.PayloadReceipt.Directory += "-changed" }, "nil-policy": func(i *Inputs) { i.Profile.Policy.Excluded = nil },
		"profile-budget":  func(i *Inputs) { i.Profile.Policy.Paths = []string{strings.Repeat("x", start.MaxProfileBytes+1)} },
		"selection-count": func(i *Inputs) { i.Profile.Policy.Paths = make([]string, handoff.MaxFiles+1) },
	} {
		t.Run(name, func(t *testing.T) {
			in := testInputs("/send-offline-invalid")
			review := testReview(t, in)
			change(&in)
			v, err := Preview(in)
			if err == nil || !reflect.DeepEqual(v, IntentPreview{}) {
				t.Fatal("invalid evidence accepted", err)
			}
			if r, err := probe(context.Background(), in, "", true, noIODeps(t)); err == nil || !reflect.DeepEqual(r, Review{}) {
				t.Fatal("invalid evidence reached probe", err)
			}
			if r, err := execute(context.Background(), in, review, review.Digest, true, true, noIODeps(t)); err == nil || !reflect.DeepEqual(r, coordinator.Result{}) {
				t.Fatal("invalid evidence reached execute", err)
			}
		})
	}
}

func TestApprovalAndCurrentBindingsRefuseBeforeIO(t *testing.T) {
	in := testInputs("/send-offline-bindings")
	v, err := Preview(in)
	if err != nil {
		t.Fatal(err)
	}
	r := testReview(t, in)
	for _, ack := range []bool{false, true} {
		for _, confirm := range []string{"", strings.Repeat("0", 64), v.Digest} {
			if ack && confirm == v.Digest {
				continue
			}
			if got, err := probe(context.Background(), in, confirm, ack, noIODeps(t)); !errors.Is(err, ErrApproval) || !reflect.DeepEqual(got, Review{}) {
				t.Fatal("probe approval ordering", err)
			}
			if got, err := Probe(context.Background(), in, confirm, ack); !errors.Is(err, ErrApproval) || !reflect.DeepEqual(got, Review{}) {
				t.Fatal("public probe approval ordering", err)
			}
		}
	}
	for _, a := range []struct {
		confirm    string
		ack, quiet bool
	}{{r.Digest, false, true}, {r.Digest, true, false}, {"", true, true}, {v.Digest, true, true}, {strings.ToUpper(r.Digest), true, true}} {
		if got, err := execute(context.Background(), in, r, a.confirm, a.ack, a.quiet, noIODeps(t)); !errors.Is(err, ErrApproval) || !reflect.DeepEqual(got, coordinator.Result{}) {
			t.Fatal("execute approval ordering", err)
		}
		if _, err := Execute(context.Background(), in, r, a.confirm, a.ack, a.quiet); !errors.Is(err, ErrApproval) {
			t.Fatal("public execute approval ordering", err)
		}
	}
	for name, change := range map[string]func(*Inputs){
		"profile-revision": func(i *Inputs) { i.Profile.Revision++ }, "source": func(i *Inputs) { i.Profile.SourceDir += "-new" },
		"worktree-parent": func(i *Inputs) {
			i.Profile.WorktreeParent += "-new"
			i.LocalReady.WorktreePath = filepath.Join(i.Profile.WorktreeParent, "handoff-"+i.OperationID)
		},
		"operation-root": func(i *Inputs) {
			i.Profile.OperationRoot += "-new"
			i.LocalReady.OperationPath = filepath.Join(i.Profile.OperationRoot, i.OperationID)
			i.LocalReady.PayloadReceipt.Directory = filepath.Join(i.LocalReady.OperationPath, "payload")
		},
		"lifecycle-state": func(i *Inputs) { i.Profile.LifecycleStateRoot += "-new" },
		"lifecycle-data":  func(i *Inputs) { i.Profile.LifecycleDataRoot += "-new" },
		"machine":         func(i *Inputs) { i.Profile.Remote.SSHHost = "other-machine"; i.Transport.Machine = "other-machine" },
		"root":            func(i *Inputs) { i.Profile.Remote.Root += "-new" }, "family": func(i *Inputs) { i.Profile.Remote.AddressFamily = "ipv6" },
		"journal": func(i *Inputs) { i.Transport.JournalRoot += "-new" }, "work": func(i *Inputs) { i.Transport.WorkDir += "-new" },
		"home": func(i *Inputs) { i.Transport.HomeDir += "-new" }, "auth": func(i *Inputs) { i.Transport.AuthSocket = "/synthetic/socket" },
		"ssh-path": func(i *Inputs) { i.Transport.SSHPath += "-new" }, "ssh-digest": func(i *Inputs) { i.Transport.SSHDigest = strings.Repeat("f", 64) },
		"helper-path": func(i *Inputs) { i.Transport.RemoteHelperPath += "-new" }, "helper-digest": func(i *Inputs) { i.Transport.RemoteHelperDigest = strings.Repeat("f", 64) },
		"local-ready-digest": func(i *Inputs) { i.LocalReady.PayloadReceipt.ManifestDigest = strings.Repeat("f", 64) },
		"local-ready-bytes":  func(i *Inputs) { i.LocalReady.PayloadReceipt.Bytes = 1 }, "attempt": func(i *Inputs) { i.AttemptID = testOther },
		"operation": func(i *Inputs) { i.OperationID = testOther; i.LocalReady = testReady(i.Profile, testOther) },
		"policy":    func(i *Inputs) { i.Profile.Policy.Paths[0] = "other.txt" }, "excluded": func(i *Inputs) { i.Profile.Policy.Excluded = []string{"private"} },
	} {
		t.Run(name, func(t *testing.T) {
			changed := SnapshotInputs(in)
			change(&changed)
			fresh, err := Preview(changed)
			if err != nil {
				t.Fatal("stale test must remain valid current intent", err)
			}
			if fresh.Digest == v.Digest {
				t.Fatal("selection not bound")
			}
			if got, err := probe(context.Background(), changed, v.Digest, true, noIODeps(t)); !errors.Is(err, ErrApproval) || !reflect.DeepEqual(got, Review{}) {
				t.Fatal("old intent reached inspection", err)
			}
			if got, err := execute(context.Background(), changed, r, r.Digest, true, true, noIODeps(t)); !errors.Is(err, ErrStale) || !reflect.DeepEqual(got, coordinator.Result{}) {
				t.Fatal("stale inputs reached inspection", err)
			}
		})
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, ctx := range []context.Context{nil, ctx} {
		if _, err := probe(ctx, in, v.Digest, true, noIODeps(t)); err == nil {
			t.Fatal("invalid context accepted")
		}
		if _, err := execute(ctx, in, r, r.Digest, true, true, noIODeps(t)); err == nil {
			t.Fatal("invalid execute context accepted")
		}
	}
}
