//go:build linux || darwin

package start

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
	"yggdrasil/internal/handoff/payload"
	"yggdrasil/internal/worktree"
)

func readyTestResult(p Profile) LocalResult {
	op := filepath.Join(p.OperationRoot, fixtureOperation)
	return LocalResult{Contract: "ygg.handoff.local-start.v1", Disposition: "local_ready", OperationID: fixtureOperation,
		OperationPath: op, WorktreePath: filepath.Join(p.WorktreeParent, "handoff-"+fixtureOperation),
		Git: "succeeded", Payload: "succeeded", LifecycleDisposition: "succeeded",
		PayloadReceipt: &payload.Receipt{Contract: "ygg.handoff.payload.v1", OperationID: fixtureOperation,
			Directory: filepath.Join(op, "payload"), ManifestDigest: strings.Repeat("a", 64), Files: len(p.Policy.Paths)}}
}

func readyTestEnvelope(t *testing.T, r LocalResult) []byte {
	t.Helper()
	data, err := json.Marshal(struct {
		Contract    string      `json:"contract"`
		Version     int         `json:"version"`
		Disposition string      `json:"disposition"`
		Warning     string      `json:"warning"`
		Plan        any         `json:"plan"`
		Local       LocalResult `json:"local_start"`
		Error       any         `json:"error"`
	}{"ygg.handoff.cli.v1", 1, "local_ready", "local only; no export approval", nil, r, nil})
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestDecodeLocalReadyClosedCompleteEnvelope(t *testing.T) {
	r := readyTestResult(testProfile())
	data := readyTestEnvelope(t, r)
	decoded, err := DecodeLocalReady(bytes.NewReader(data))
	if err != nil || !reflect.DeepEqual(decoded, r) {
		t.Fatalf("complete zero-byte success: %+v %v", decoded, err)
	}
	var root map[string]any
	if json.Unmarshal(data, &root) != nil {
		t.Fatal("fixture JSON")
	}
	var walk func(map[string]any, string)
	walk = func(object map[string]any, prefix string) {
		for key, original := range object {
			for _, kind := range []string{"missing", "null", "alias", "unknown"} {
				if kind == "null" && original == nil {
					continue // Exactly plan:null and error:null are required.
				}
				t.Run(prefix+key+"/"+kind, func(t *testing.T) {
					switch kind {
					case "missing":
						delete(object, key)
					case "null":
						object[key] = nil
					case "alias":
						delete(object, key)
						object[strings.ToUpper(key)] = original
					case "unknown":
						object["unknown_field"] = false
					}
					changed, _ := json.Marshal(root)
					if got, err := DecodeLocalReady(bytes.NewReader(changed)); err == nil || !reflect.DeepEqual(got, LocalResult{}) {
						t.Fatalf("incomplete saved success accepted: %+v %v", got, err)
					}
					delete(object, strings.ToUpper(key))
					delete(object, "unknown_field")
					object[key] = original
				})
			}
			if nested, ok := original.(map[string]any); ok {
				walk(nested, prefix+key+"/")
			}
		}
	}
	walk(root, "")
	plain, _ := json.Marshal(r)
	for name, changed := range map[string][]byte{
		"plain":                plain,
		"trailing":             append(append([]byte{}, data...), []byte(" {}")...),
		"duplicate":            append([]byte(`{"version":1,`), data[1:]...),
		"nested duplicate":     bytes.Replace(data, []byte(`"bytes":0`), []byte(`"bytes":0,"bytes":0`), 1),
		"empty warning":        bytes.Replace(data, []byte(`"warning":"local only; no export approval"`), []byte(`"warning":""`), 1),
		"false omitted":        bytes.Replace(data, []byte(`"lifecycle_historical":false,`), nil, 1),
		"empty optional error": bytes.Replace(data, []byte(`"git":"succeeded"`), []byte(`"lifecycle_error_code":"","git":"succeeded"`), 1),
		"historical":           bytes.Replace(data, []byte(`"lifecycle_historical":false`), []byte(`"lifecycle_historical":true`), 1),
		"partial":              bytes.Replace(data, []byte(`"git":"succeeded"`), []byte(`"git":"unknown"`), 1),
		"help":                 append([]byte(`{"help":"not a success",`), data[1:]...),
		"unicode value":        bytes.Replace(data, []byte(`local only; no export approval`), []byte(`\ud800`), 1),
		"unicode key":          bytes.Replace(data, []byte(`"warning"`), []byte(`"\ud800"`), 1),
		"invalid utf8":         bytes.Replace(data, []byte(`local only; no export approval`), []byte{0xff}, 1),
		"bound":                bytes.Repeat([]byte(" "), MaxPreviewBytes+1),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := DecodeLocalReady(bytes.NewReader(changed)); err == nil {
				t.Fatal("invalid saved envelope accepted")
			}
		})
	}
	if _, err := DecodeLocalReady(io.MultiReader(bytes.NewReader(data), readyFailReader{})); err == nil {
		t.Fatal("read failure accepted")
	}
}

type readyFailReader struct{}

func (readyFailReader) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

func TestValidateLocalReadyPureAndAdmission(t *testing.T) {
	p := testProfile() // These configured paths need not exist.
	r := readyTestResult(p)
	if err := ValidateLocalReady(p, fixtureOperation, r); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"operation", "operation path", "worktree path", "payload path", "receipt operation", "receipt count", "receipt bytes", "receipt digest", "historical", "lifecycle error", "profile"} {
		t.Run(kind, func(t *testing.T) {
			p := p
			r := readyTestResult(p)
			switch kind {
			case "operation":
				r.OperationID = "../redirect"
			case "operation path":
				r.OperationPath += "-other"
			case "worktree path":
				r.WorktreePath += "-other"
			case "payload path":
				r.PayloadReceipt.Directory += "-other"
			case "receipt operation":
				r.PayloadReceipt.OperationID = "other"
			case "receipt count":
				r.PayloadReceipt.Files++
			case "receipt bytes":
				r.PayloadReceipt.Bytes = -1
			case "receipt digest":
				r.PayloadReceipt.ManifestDigest = "invalid"
			case "historical":
				r.LifecycleHistorical = true
			case "lifecycle error":
				r.LifecycleErrorCode = "uncertain"
			case "profile":
				p.OperationRoot += "-other"
			}
			if ValidateLocalReady(p, fixtureOperation, r) == nil {
				t.Fatal("bad pure assertion accepted")
			}
		})
	}
	if _, err := OpenLocalReady(context.Background(), p, fixtureOperation, r, false); !errors.Is(err, ErrApproval) {
		t.Fatal("ack must precede nonexistent storage", err)
	}
	if _, err := OpenLocalReady(nil, p, fixtureOperation, r, true); !errors.Is(err, ErrRequest) {
		t.Fatal("nil context must precede storage", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := OpenLocalReady(ctx, p, fixtureOperation, r, true); !errors.Is(err, ErrRequest) {
		t.Fatal("canceled context must precede storage", err)
	}
}

func TestOpenLocalReadyCompletedOperation(t *testing.T) {
	for _, selected := range []bool{false, true} {
		t.Run(map[bool]string{false: "v1", true: "resolved-v2"}[selected], func(t *testing.T) {
			p, plan, approval, deps := localFixture(t, false)
			if selected {
				var err error
				p, err = DecodeSelectedProfile(profileTestJSON(t, selectionTestProfile(p)), p.Remote.SSHHost)
				if err != nil {
					t.Fatal(err)
				}
			}
			result, err := executeLocal(context.Background(), p, plan, approval, deps)
			if err != nil {
				t.Fatal(err)
			}
			ack, err := DecodeLocalReady(bytes.NewReader(readyTestEnvelope(t, result)))
			if err != nil {
				t.Fatal(err)
			}
			// Reopen must not discover Git or even require the source checkout.
			if err := os.Rename(p.SourceDir, p.SourceDir+"-offline"); err != nil {
				t.Fatal(err)
			}
			inspection, err := OpenLocalReady(context.Background(), p, plan.OperationID, ack, true)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = inspection.Retained.Close() })
			if !reflect.DeepEqual(inspection.Plan, plan) || inspection.Expected.ManifestDigest != ack.PayloadReceipt.ManifestDigest {
				t.Fatal("reopen changed reviewed scope")
			}
			if inspection.Checkout.RepoID != plan.Source.RepoID || inspection.Checkout.NamespaceID == "" || inspection.Checkout.CheckoutID == "" || inspection.Checkout.CheckoutRef == "" ||
				inspection.Checkout.Path != plan.Worktree.Path || inspection.Checkout.Branch != plan.Worktree.Branch || inspection.Checkout.BaseCommit != plan.Source.BaseCommit {
				t.Fatal("missing or redirected historical checkout proof")
			}
			if err := inspection.Retained.ValidateExport(payload.ExportApproval{}); err == nil {
				t.Fatal("inspection granted export approval")
			}
			if err := inspection.Retained.Close(); err != nil {
				t.Fatal(err)
			}
			changed := p
			changed.Revision++
			got, err := OpenLocalReady(context.Background(), changed, plan.OperationID, ack, true)
			if got != nil {
				t.Cleanup(func() { _ = got.Retained.Close() })
			}
			if err == nil || got != nil {
				t.Fatal("changed current profile accepted")
			}
		})
	}
}

func TestOpenLocalReadyUsesCapturedCheckoutBytes(t *testing.T) {
	p, _, _, deps := localFixture(t, false)
	fixtureGit(t, p.SourceDir, "config", "core.autocrlf", "true")
	plan, err := preview(context.Background(), p, Args{OperationID: fixtureOperation, Branch: "feature/captured-eol", Base: "HEAD"})
	if err != nil {
		t.Fatal(err)
	}
	approval := LocalApproval{Confirmed: true, Quiescent: true, PlanDigest: plan.Digest, ProfileDigest: plan.ProfileDigest, PolicyDigest: plan.PolicyDigest}
	result, err := executeLocal(context.Background(), p, plan, approval, deps)
	if err != nil {
		t.Fatal(err)
	}
	var committedBytes int64
	for _, f := range plan.Files {
		committedBytes += f.Size
	}
	if result.PayloadReceipt.Bytes <= committedBytes {
		t.Fatal("fixture did not produce a larger CRLF checkout representation")
	}
	inspection, err := OpenLocalReady(context.Background(), p, plan.OperationID, result, true)
	if err != nil {
		t.Fatal("acknowledged capture was incorrectly compared to committed blob bytes", err)
	}
	t.Cleanup(func() { _ = inspection.Retained.Close() })
	var capturedBytes int64
	for _, f := range inspection.Retained.Manifest().Files {
		capturedBytes += f.Size
	}
	if capturedBytes != result.PayloadReceipt.Bytes {
		t.Fatal("reopen lost the actual captured-byte binding")
	}
}

func TestReadyCreateAcceptsExactSuccessfulProducerResponse(t *testing.T) {
	p, plan, approval, deps := localFixture(t, false)
	apply := deps.apply
	var created worktree.Response
	deps.apply = func(ctx context.Context, engine worktree.Engine, request worktree.Request) worktree.Response {
		created = apply(ctx, engine, request)
		return created
	}
	if _, err := executeLocal(context.Background(), p, plan, approval, deps); err != nil {
		t.Fatal(err)
	}
	if created.Checkout == nil || created.Checkout.CheckoutID == nil || created.Receipt == nil ||
		*created.Checkout.CheckoutID != created.Receipt.CheckoutID {
		t.Fatal("successful producer did not include its registered checkout")
	}
	data, err := json.Marshal(created)
	if err != nil {
		t.Fatal(err)
	}
	if err := readyCreate(data, p, plan); err != nil {
		t.Fatal("exact successful producer response refused", err)
	}
	// This is the actual producer's complete nested checkout, not a synthetic
	// reduced response that could hide null, omission or binding regressions.
	for _, kind := range []string{"missing checkout", "null checkout", "missing id", "null id", "wrong id", "wrong ref", "wrong path", "wrong branch", "wrong head", "unavailable", "missing false", "historical", "missing next actions", "empty next actions", "wrong next action", "wrong next operation", "extra next action", "missing next operation"} {
		t.Run(kind, func(t *testing.T) {
			var object map[string]json.RawMessage
			var checkout map[string]json.RawMessage
			if json.Unmarshal(data, &object) != nil || json.Unmarshal(object["checkout"], &checkout) != nil {
				t.Fatal("producer JSON")
			}
			switch kind {
			case "missing checkout":
				delete(object, "checkout")
			case "null checkout":
				object["checkout"] = json.RawMessage(`null`)
			case "historical":
				object["historical"] = json.RawMessage(`true`)
			case "missing next actions":
				delete(object, "next_actions")
			case "empty next actions":
				object["next_actions"] = json.RawMessage(`[]`)
			case "wrong next action", "wrong next operation", "extra next action", "missing next operation":
				var actions []map[string]json.RawMessage
				if json.Unmarshal(object["next_actions"], &actions) != nil || len(actions) != 1 {
					t.Fatal("producer inspection hint")
				}
				switch kind {
				case "wrong next action":
					actions[0]["action"] = json.RawMessage(`"operation.retry"`)
				case "wrong next operation":
					actions[0]["operation_id"] = json.RawMessage(`"11111111-1111-4111-8111-111111111111"`)
				case "extra next action":
					actions = append(actions, actions[0])
				case "missing next operation":
					delete(actions[0], "operation_id")
				}
				object["next_actions"], err = json.Marshal(actions)
				if err != nil {
					t.Fatal(err)
				}
			default:
				switch kind {
				case "missing id":
					delete(checkout, "checkout_id")
				case "null id":
					checkout["checkout_id"] = json.RawMessage(`null`)
				case "wrong id":
					checkout["checkout_id"] = json.RawMessage(`"different-checkout"`)
				case "wrong ref":
					checkout["checkout_ref"] = json.RawMessage(`"different-ref"`)
				case "wrong path":
					checkout["path"] = json.RawMessage(`"/not-the-reviewed-checkout"`)
				case "wrong branch":
					checkout["branch"] = json.RawMessage(`"different-branch"`)
				case "wrong head":
					checkout["head"] = json.RawMessage(`"different-head"`)
				case "unavailable":
					checkout["available"] = json.RawMessage(`false`)
				case "missing false":
					delete(checkout, "bare")
				}
				object["checkout"], err = json.Marshal(checkout)
				if err != nil {
					t.Fatal(err)
				}
			}
			changed, err := json.Marshal(object)
			if err != nil {
				t.Fatal(err)
			}
			if err := readyCreate(changed, p, plan); err == nil {
				t.Fatal("malformed or inconsistent producer response accepted")
			}
		})
	}
}

func TestOpenLocalReadyRefusesIncompleteAndUnsafeEvidence(t *testing.T) {
	p, plan, approval, deps := localFixture(t, false)
	result, err := executeLocal(context.Background(), p, plan, approval, deps)
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"missing", "symlink", "hardlink", "fifo", "unsafe mode", "oversize", "partial", "historical", "missing nullable", "missing phase", "receipt mismatch", "workspace", "incarnation", "started", "policy", "payload receipt"} {
		t.Run(kind, func(t *testing.T) {
			name := "create-result.json"
			switch kind {
			case "workspace", "incarnation":
				name = "intent.json"
			case "started":
				name = "create-started.json"
			case "policy":
				name = "payload-started.json"
			case "payload receipt":
				name = "payload-result.json"
			}
			path := filepath.Join(result.OperationPath, name)
			original, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
					t.Error(err)
				}
				if err := os.WriteFile(path, original, 0600); err != nil {
					t.Error(err)
				}
			})
			changed := original
			switch kind {
			case "missing":
			case "symlink":
				err = os.Symlink(filepath.Join(result.OperationPath, "intent.json"), path)
			case "hardlink":
				err = os.Link(filepath.Join(result.OperationPath, "intent.json"), path)
			case "fifo":
				err = unix.Mkfifo(path, 0600)
			case "oversize":
				changed = bytes.Repeat([]byte(" "), MaxPreviewBytes+1)
			case "partial":
				changed = bytes.Replace(original, []byte(`"disposition":"succeeded"`), []byte(`"disposition":"partial"`), 1)
			case "historical":
				changed = append([]byte(`{"historical":true,`), original[1:]...)
			case "missing nullable":
				changed = bytes.Replace(original, []byte(`"attempt_id":null,`), nil, 1)
			case "missing phase":
				changed = bytes.ReplaceAll(original, []byte(`"setup":{"state":"not_requested"},`), nil)
			case "receipt mismatch":
				changed = bytes.Replace(original, []byte(`"status":"complete"`), []byte(`"status":"prepared"`), 1)
			case "workspace", "incarnation":
				var object map[string]json.RawMessage
				_ = json.Unmarshal(original, &object)
				key := "workspace_id"
				if kind == "incarnation" {
					key = kind
				}
				object[key] = json.RawMessage(`"11111111-1111-4111-8111-111111111111"`)
				changed, _ = json.Marshal(object)
			case "started", "policy":
				changed = bytes.Replace(original, []byte(`":"`), []byte(`":"wrong-`), 1)
			case "payload receipt":
				changed = bytes.Replace(original, []byte(result.PayloadReceipt.ManifestDigest), []byte(strings.Repeat("f", 64)), 1)
			}
			if kind != "missing" && kind != "symlink" && kind != "hardlink" && kind != "fifo" {
				err = os.WriteFile(path, changed, 0600)
				if kind == "unsafe mode" && err == nil {
					err = os.Chmod(path, 0644)
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			got, err := OpenLocalReady(context.Background(), p, plan.OperationID, result, true)
			if got != nil {
				t.Cleanup(func() { _ = got.Retained.Close() })
			}
			if err == nil || got != nil {
				t.Fatalf("unsafe evidence accepted: %+v %v", got, err)
			}
			if _, err := os.Stat(result.WorktreePath); err != nil {
				t.Fatal("inspection changed worktree", err)
			}
		})
	}
	inspection, err := OpenLocalReady(context.Background(), p, plan.OperationID, result, true)
	if err != nil {
		t.Fatal("refusals damaged retained operation", err)
	}
	t.Cleanup(func() { _ = inspection.Retained.Close() })
	if err := inspection.Retained.Close(); err != nil {
		t.Fatal(err)
	}
}
