package payload_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"

	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/capture"
	"yggdrasil/internal/handoff/payload"
)

const (
	storeOperation   = "11111111-1111-4111-8111-111111111111"
	storeWorkspace   = "22222222-2222-4222-8222-222222222222"
	storeIncarnation = "33333333-3333-4333-8333-333333333333"
	storePolicy      = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
)

func storeMust(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func storeBase(t *testing.T) string {
	t.Helper()
	// Resolve only the fixture base, never a path under test.
	base, err := filepath.EvalSymlinks(t.TempDir())
	storeMust(t, err)
	storeMust(t, os.Chmod(base, 0700))
	return base
}

func storeRoot(t *testing.T) string {
	t.Helper()
	root := filepath.Join(storeBase(t), "operations")
	storeMust(t, os.Mkdir(root, 0700))
	return root
}

func storeBegin(t *testing.T, root string) *payload.Operation {
	t.Helper()
	op, err := payload.Begin(root, storeOperation, map[string]string{"action": "localStart"})
	if op != nil {
		t.Cleanup(func() { storeMust(t, op.Close()) })
	}
	storeMust(t, err)
	if op == nil || op.Path() != filepath.Join(root, storeOperation) {
		t.Fatalf("unexpected operation: %v", op)
	}
	return op
}

func storeRead(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	storeMust(t, err)
	return data
}

func storePrivate(t *testing.T, path string, dir bool) {
	t.Helper()
	info, err := os.Lstat(path)
	storeMust(t, err)
	mode := os.FileMode(0600)
	if dir {
		mode = 0700
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != uint32(os.Geteuid()) || info.IsDir() != dir || info.Mode().Perm() != mode || info.Mode()&(os.ModeSymlink|os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 || !dir && (!info.Mode().IsRegular() || stat.Nlink != 1) {
		t.Fatalf("not private owned storage: %s: %v", path, info.Mode())
	}
}

type storeSource struct {
	path string
	data []byte
	mode os.FileMode
	info os.FileInfo
}

func storeSelection(t *testing.T, large bool) (capture.Selection, capture.Approval, []storeSource) {
	t.Helper()
	root := filepath.Join(storeBase(t), "source")
	storeMust(t, os.Mkdir(root, 0700))
	fixtures := []storeSource{
		{path: "python/app/__init__.py", data: []byte{}, mode: 0600},
		{path: "python/app/main.py", data: []byte("def greet():\n    return 'fixture only'\n"), mode: 0700},
		{path: "typescript/package.json", data: []byte("{\"private\":true}\n"), mode: 0600},
		{path: "typescript/src/main.ts", data: []byte("export const value: string = 'fixture only';\n"), mode: 0600},
	}
	if large {
		fixtures = []storeSource{{path: "bounded.ts", data: bytes.Repeat([]byte("x"), 1<<20), mode: 0600}}
	}
	paths := make([]string, len(fixtures))
	for i := range fixtures {
		f := &fixtures[i]
		full := filepath.Join(root, filepath.FromSlash(f.path))
		storeMust(t, os.MkdirAll(filepath.Dir(full), 0700))
		storeMust(t, os.WriteFile(full, f.data, 0600))
		storeMust(t, os.Chmod(full, f.mode))
		var err error
		f.info, err = os.Lstat(full)
		storeMust(t, err)
		paths[i] = f.path
	}
	ref, err := capture.InspectRoot(root)
	storeMust(t, err)
	selected := capture.Selection{Root: ref, Paths: paths, Excluded: []string{"private"}}
	approval := capture.Approval{Approved: true, Root: ref, PolicyDigest: storePolicy,
		Paths: append([]string{}, paths...), Excluded: []string{"private"}}
	return selected, approval, fixtures
}

func storeUnchanged(t *testing.T, root string, fixtures []storeSource) {
	t.Helper()
	want := map[string]bool{".": true}
	for _, f := range fixtures {
		full := filepath.Join(root, filepath.FromSlash(f.path))
		info, err := os.Lstat(full)
		storeMust(t, err)
		if !bytes.Equal(storeRead(t, full), f.data) || !os.SameFile(f.info, info) || f.info.Mode() != info.Mode() || f.info.Size() != info.Size() || !f.info.ModTime().Equal(info.ModTime()) {
			t.Fatalf("source mutated: %s", f.path)
		}
		for name := f.path; name != "."; name = filepath.Dir(name) {
			want[name] = true
		}
	}
	storeMust(t, filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if !want[rel] {
			t.Errorf("unexpected source entry: %s", rel)
		}
		delete(want, rel)
		return nil
	}))
	if len(want) != 0 {
		t.Fatalf("missing source entries: %v", want)
	}
}

func storeNotReady(t *testing.T, op *payload.Operation, receipt payload.Receipt, err error) {
	t.Helper()
	if err == nil || receipt != (payload.Receipt{}) {
		t.Fatalf("failure claimed receipt: %+v, %v", receipt, err)
	}
	storePrivate(t, op.Path(), true)
	storePrivate(t, filepath.Join(op.Path(), "intent.json"), false)
	if _, err := os.Lstat(filepath.Join(op.Path(), "payload", "ready.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failed operation has readiness or unexpected lookup error: %v", err)
	}
}

func TestStoreBuildRetainsApprovedRawPayload(t *testing.T) {
	for _, large := range []bool{false, true} {
		t.Run(fmt.Sprintf("oneMiB=%t", large), func(t *testing.T) {
			root := storeRoot(t)
			op := storeBegin(t, root)
			selected, approval, fixtures := storeSelection(t, large)
			savedSelection := capture.Selection{Root: selected.Root, Paths: append([]string{}, selected.Paths...), Excluded: append([]string{}, selected.Excluded...)}
			savedApproval := approval
			savedApproval.Paths = append([]string{}, approval.Paths...)
			savedApproval.Excluded = append([]string{}, approval.Excluded...)
			receipt, err := op.Build(context.Background(), selected, approval, storeWorkspace, storeIncarnation)
			storeMust(t, err)
			dir := filepath.Join(op.Path(), "payload")
			manifestBytes := storeRead(t, filepath.Join(dir, "manifest.json"))
			manifest, err := handoff.DecodeExport(manifestBytes)
			storeMust(t, err)
			wantFiles := make([]handoff.File, len(fixtures))
			var total int64
			for i, f := range fixtures {
				sum := sha256.Sum256(f.data)
				mode := handoff.Regular
				if f.mode&0111 != 0 {
					mode = handoff.Executable
				}
				wantFiles[i] = handoff.File{Path: f.path, Size: int64(len(f.data)), SHA256: hex.EncodeToString(sum[:]), Mode: mode}
				blob := filepath.Join(dir, "files", fmt.Sprintf("%06d.bin", i))
				storePrivate(t, blob, false)
				if !bytes.Equal(storeRead(t, blob), f.data) {
					t.Fatalf("raw blob differs for %s", f.path)
				}
				total += int64(len(f.data))
			}
			wantManifest := handoff.Export{Contract: handoff.Contract, Version: handoff.Version,
				OperationID: storeOperation, WorkspaceID: storeWorkspace, Incarnation: storeIncarnation,
				PolicyDigest: storePolicy, Files: wantFiles}
			if !reflect.DeepEqual(manifest, wantManifest) {
				t.Fatalf("manifest = %+v; want %+v", manifest, wantManifest)
			}
			canonical, err := json.Marshal(wantManifest)
			storeMust(t, err)
			sum := sha256.Sum256(canonical)
			wantReceipt := payload.Receipt{Contract: "ygg.handoff.payload.v1", OperationID: storeOperation,
				Directory: dir, ManifestDigest: hex.EncodeToString(sum[:]), Files: len(fixtures), Bytes: total}
			if receipt != wantReceipt || !bytes.Equal(manifestBytes, canonical) {
				t.Fatalf("receipt/canonical manifest mismatch: %+v", receipt)
			}
			digest, err := manifest.Digest()
			storeMust(t, err)
			if digest != receipt.ManifestDigest {
				t.Fatal("manifest digest differs from receipt")
			}
			readyBytes := storeRead(t, filepath.Join(dir, "ready.json"))
			var ready payload.Receipt
			storeMust(t, json.Unmarshal(readyBytes, &ready))
			if ready != receipt {
				t.Fatalf("ready = %+v; receipt = %+v", ready, receipt)
			}
			for _, path := range []string{root, op.Path(), dir, filepath.Join(dir, "files")} {
				storePrivate(t, path, true)
			}
			for _, name := range []string{"manifest.json", "ready.json"} {
				storePrivate(t, filepath.Join(dir, name), false)
			}
			entries, err := os.ReadDir(filepath.Join(dir, "files"))
			storeMust(t, err)
			if len(entries) != len(fixtures) {
				t.Fatalf("extra/missing blobs: %v", entries)
			}
			second, err := op.Build(context.Background(), selected, approval, storeWorkspace, storeIncarnation)
			if err == nil || second != (payload.Receipt{}) {
				t.Fatalf("second Build replayed: %+v, %v", second, err)
			}
			if !bytes.Equal(readyBytes, storeRead(t, filepath.Join(dir, "ready.json"))) || !bytes.Equal(manifestBytes, storeRead(t, filepath.Join(dir, "manifest.json"))) {
				t.Fatal("second Build overwrote retained evidence")
			}
			for i, f := range fixtures {
				if !bytes.Equal(storeRead(t, filepath.Join(dir, "files", fmt.Sprintf("%06d.bin", i))), f.data) {
					t.Fatal("second Build overwrote blob")
				}
			}
			if !reflect.DeepEqual(selected, savedSelection) || !reflect.DeepEqual(approval, savedApproval) {
				t.Fatal("Build mutated caller-owned selection/approval")
			}
			storeUnchanged(t, selected.Root.Path, fixtures)
		})
	}
}

func TestStoreIntentAndRecordsCreateOnly(t *testing.T) {
	root := storeRoot(t)
	op := storeBegin(t, root)
	intentPath := filepath.Join(op.Path(), "intent.json")
	intent := storeRead(t, intentPath)
	if string(intent) != `{"action":"localStart"}` {
		t.Fatalf("intent = %s", intent)
	}
	if err := op.Record("intent.json", "replacement"); !errors.Is(err, payload.ErrIO) {
		t.Fatalf("intent overwrite = %v", err)
	}
	for _, name := range []string{"create-started.json", "create-result.json", "payload-started.json", "payload-result.json"} {
		storeMust(t, op.Record(name, map[string]bool{"fixture": true}))
		path := filepath.Join(op.Path(), name)
		before := storeRead(t, path)
		storePrivate(t, path, false)
		if err := op.Record(name, "replacement"); !errors.Is(err, payload.ErrIO) {
			t.Fatalf("record overwrite = %v", err)
		}
		if !bytes.Equal(before, storeRead(t, path)) {
			t.Fatal("record overwritten")
		}
	}
	for _, name := range []string{"", "other.json", "../escape.json", "payload/ready.json", "ready.json", "/intent.json"} {
		if err := op.Record(name, "no"); !errors.Is(err, payload.ErrStore) {
			t.Fatalf("invalid Record(%q) = %v", name, err)
		}
	}
	storeMust(t, os.WriteFile(filepath.Join(op.Path(), "sentinel"), []byte("keep"), 0600))
	other, err := payload.Begin(root, storeOperation, "replacement")
	if other != nil {
		storeMust(t, other.Close())
	}
	if !errors.Is(err, payload.ErrExists) || other != nil {
		t.Fatalf("collision = %v, %v", other, err)
	}
	if !bytes.Equal(intent, storeRead(t, intentPath)) || string(storeRead(t, filepath.Join(op.Path(), "sentinel"))) != "keep" {
		t.Fatal("collision modified existing operation")
	}
}

func TestStoreRecordBoundaries(t *testing.T) {
	op := storeBegin(t, storeRoot(t))
	// JSON string quotes count toward the one-MiB encoded record limit.
	storeMust(t, op.Record("create-started.json", strings.Repeat("x", (1<<20)-2)))
	if len(storeRead(t, filepath.Join(op.Path(), "create-started.json"))) != 1<<20 {
		t.Fatal("exact record boundary not retained")
	}
	for _, value := range []any{strings.Repeat("x", (1<<20)-1), make(chan int)} {
		if err := op.Record("create-result.json", value); !errors.Is(err, payload.ErrStore) {
			t.Fatalf("oversized/unencodable record = %v", err)
		}
		if _, err := os.Lstat(filepath.Join(op.Path(), "create-result.json")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("rejected record created evidence: %v", err)
		}
	}
	storeMust(t, op.Record("create-result.json", "small retry"))
}

func TestStoreRecordRefusesExistingLinks(t *testing.T) {
	for _, kind := range []string{"symlink", "hardlink"} {
		t.Run(kind, func(t *testing.T) {
			op := storeBegin(t, storeRoot(t))
			target := filepath.Join(op.Path(), "sentinel")
			storeMust(t, os.WriteFile(target, []byte("keep"), 0600))
			path := filepath.Join(op.Path(), "create-result.json")
			if kind == "symlink" {
				storeMust(t, os.Symlink(target, path))
			} else {
				storeMust(t, os.Link(target, path))
			}
			before, err := os.Lstat(path)
			storeMust(t, err)
			if err := op.Record("create-result.json", "replacement"); !errors.Is(err, payload.ErrIO) {
				t.Fatalf("linked record = %v", err)
			}
			after, err := os.Lstat(path)
			storeMust(t, err)
			if !os.SameFile(before, after) || before.Mode() != after.Mode() || string(storeRead(t, target)) != "keep" {
				t.Fatal("existing record link or target modified")
			}
		})
	}
}

func TestStoreBeginFailedIntentPreservesReservation(t *testing.T) {
	root := storeRoot(t)
	op, err := payload.Begin(root, storeOperation, make(chan int))
	if op != nil {
		t.Cleanup(func() { storeMust(t, op.Close()) })
	}
	if !errors.Is(err, payload.ErrStore) || op == nil {
		t.Fatalf("failed intent = %v, %v", op, err)
	}
	storePrivate(t, op.Path(), true)
	if _, err := os.Lstat(filepath.Join(op.Path(), "intent.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failed intent unexpectedly retained: %v", err)
	}
	second, err := payload.Begin(root, storeOperation, "do not replay")
	if second != nil {
		storeMust(t, second.Close())
	}
	if !errors.Is(err, payload.ErrExists) || second != nil {
		t.Fatalf("failed reservation adopted: %v, %v", second, err)
	}
}

func TestStoreRootMustAlreadyBePhysicalPrivateDirectory(t *testing.T) {
	for _, kind := range []string{"missing", "symlink", "ancestor-symlink", "file", "hardlink", "fifo", "permissions", "special-mode", "noncanonical"} {
		t.Run(kind, func(t *testing.T) {
			base := storeBase(t)
			root := filepath.Join(base, "operations")
			switch kind {
			case "missing":
			case "file", "hardlink":
				storeMust(t, os.WriteFile(root, []byte("keep"), 0600))
				if kind == "hardlink" {
					storeMust(t, os.Link(root, filepath.Join(base, "alias")))
				}
			case "fifo":
				storeMust(t, syscall.Mkfifo(root, 0600))
			case "symlink", "ancestor-symlink":
				physical := filepath.Join(base, "physical")
				storeMust(t, os.Mkdir(physical, 0700))
				storeMust(t, os.Symlink(physical, root))
				if kind == "ancestor-symlink" {
					storeMust(t, os.Mkdir(filepath.Join(physical, "nested"), 0700))
					root = filepath.Join(root, "nested")
				}
			default:
				storeMust(t, os.Mkdir(root, 0700))
				if kind == "permissions" {
					storeMust(t, os.Chmod(root, 0750))
				} else if kind == "special-mode" {
					storeMust(t, os.Chmod(root, 0700|os.ModeSticky))
				} else {
					root += "/."
				}
			}
			file, err := payload.OpenRoot(root)
			if file != nil {
				storeMust(t, file.Close())
			}
			if !errors.Is(err, payload.ErrStore) || file != nil {
				t.Fatalf("unsafe root accepted: %v, %v", file, err)
			}
			op, err := payload.Begin(root, storeOperation, "no adoption")
			if op != nil {
				storeMust(t, op.Close())
			}
			if !errors.Is(err, payload.ErrStore) || op != nil {
				t.Fatalf("unsafe Begin = %v, %v", op, err)
			}
			if kind == "missing" {
				if _, err := os.Lstat(root); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("missing root created: %v", err)
				}
			} else if kind == "file" || kind == "hardlink" {
				if string(storeRead(t, root)) != "keep" {
					t.Fatal("root file modified")
				}
			} else if kind != "fifo" {
				if _, err := os.Lstat(filepath.Join(root, storeOperation)); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("unsafe root adopted: %v", err)
				}
			}
		})
	}
	root := storeRoot(t)
	file, err := payload.OpenRoot(root)
	storeMust(t, err)
	storeMust(t, file.Close())
	storePrivate(t, root, true)
	for _, id := range []string{"", "../escape", strings.ToUpper(storeOperation[:8]) + "-1111-4111-8111-ABCDEFABCDEF", "11111111-1111-1111-8111-111111111111"} {
		op, err := payload.Begin(root, id, "no")
		if op != nil {
			storeMust(t, op.Close())
		}
		if !errors.Is(err, payload.ErrStore) || op != nil {
			t.Fatalf("invalid operation ID accepted: %v, %v", op, err)
		}
	}
	entries, err := os.ReadDir(root)
	storeMust(t, err)
	if len(entries) != 0 {
		t.Fatal("invalid IDs created operations")
	}
}

func TestStoreForeignRootOwnership(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("foreign-UID fixture requires existing euid 0; no privilege acquisition")
	}
	root := storeRoot(t)
	if err := os.Chown(root, 1, -1); err != nil {
		if errors.Is(err, syscall.EPERM) {
			t.Skip("fixture filesystem refuses ownership changes")
		}
		t.Fatal(err)
	}
	t.Cleanup(func() { storeMust(t, os.Chown(root, os.Geteuid(), -1)) })
	file, err := payload.OpenRoot(root)
	if file != nil {
		storeMust(t, file.Close())
	}
	if !errors.Is(err, payload.ErrStore) || file != nil {
		t.Fatalf("foreign root = %v, %v", file, err)
	}
	op, err := payload.Begin(root, storeOperation, "no")
	if op != nil {
		storeMust(t, op.Close())
	}
	if !errors.Is(err, payload.ErrStore) || op != nil {
		t.Fatalf("foreign Begin = %v, %v", op, err)
	}
	entries, err := os.ReadDir(root)
	storeMust(t, err)
	if len(entries) != 0 {
		t.Fatal("foreign root adopted")
	}
}

func TestStoreBuildFailureNeverReady(t *testing.T) {
	for _, kind := range []string{"nil-context", "canceled", "revoked", "stale-approval", "workspace", "incarnation", "duplicate-identity", "source-symlink", "source-hardlink", "source-fifo", "source-permissions", "payload-collision"} {
		t.Run(kind, func(t *testing.T) {
			op := storeBegin(t, storeRoot(t))
			selected, approval, _ := storeSelection(t, false)
			ctx := context.Background()
			workspace, incarnation := storeWorkspace, storeIncarnation
			full := filepath.Join(selected.Root.Path, filepath.FromSlash(selected.Paths[0]))
			switch kind {
			case "nil-context":
				ctx = nil
			case "canceled":
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			case "revoked":
				approval.Approved = false
			case "stale-approval":
				approval.Root.Identity = "0:0"
			case "workspace":
				workspace = "invalid"
			case "incarnation":
				incarnation = "33333333-3333-1333-8333-333333333333"
			case "duplicate-identity":
				workspace = storeOperation
			case "source-symlink":
				storeMust(t, os.Rename(full, full+".original"))
				storeMust(t, os.Symlink(full+".original", full))
			case "source-hardlink":
				storeMust(t, os.Link(full, full+".alias"))
			case "source-fifo":
				storeMust(t, os.Remove(full))
				storeMust(t, syscall.Mkfifo(full, 0600))
			case "source-permissions":
				storeMust(t, os.Chmod(full, 0620))
			case "payload-collision":
				storeMust(t, os.Mkdir(filepath.Join(op.Path(), "payload"), 0700))
				storeMust(t, os.WriteFile(filepath.Join(op.Path(), "payload", "sentinel"), []byte("keep"), 0600))
			}
			intent := storeRead(t, filepath.Join(op.Path(), "intent.json"))
			receipt, err := op.Build(ctx, selected, approval, workspace, incarnation)
			storeNotReady(t, op, receipt, err)
			if !bytes.Equal(intent, storeRead(t, filepath.Join(op.Path(), "intent.json"))) {
				t.Fatal("failure changed intent")
			}
			if kind == "payload-collision" {
				if string(storeRead(t, filepath.Join(op.Path(), "payload", "sentinel"))) != "keep" {
					t.Fatal("collision staging removed or overwritten")
				}
				storePrivate(t, filepath.Join(op.Path(), "payload"), true)
			}
		})
	}
}

func TestStoreReplacedOperationAndClosedHandleRefuse(t *testing.T) {
	for _, kind := range []string{"replaced", "replaced-root", "closed"} {
		t.Run(kind, func(t *testing.T) {
			root := storeRoot(t)
			op, err := payload.Begin(root, storeOperation, "fixture")
			storeMust(t, err)
			closed := false
			t.Cleanup(func() {
				if !closed {
					storeMust(t, op.Close())
				}
			})
			selected, approval, fixtures := storeSelection(t, false)
			old := op.Path()
			if kind != "closed" {
				if kind == "replaced-root" {
					storeMust(t, os.Rename(root, root+"-original"))
					old = filepath.Join(root+"-original", storeOperation)
					storeMust(t, os.Mkdir(root, 0700))
				} else {
					old += "-original"
					storeMust(t, os.Rename(op.Path(), old))
				}
				storeMust(t, os.Mkdir(op.Path(), 0700))
				storeMust(t, os.WriteFile(filepath.Join(op.Path(), "sentinel"), []byte("replacement"), 0600))
			} else {
				storeMust(t, op.Close())
				closed = true
			}
			if err := op.Record("create-started.json", "no"); !errors.Is(err, payload.ErrStore) {
				t.Fatalf("invalid handle Record = %v", err)
			}
			receipt, err := op.Build(context.Background(), selected, approval, storeWorkspace, storeIncarnation)
			if !errors.Is(err, payload.ErrStore) || receipt != (payload.Receipt{}) {
				t.Fatalf("invalid handle Build = %+v, %v", receipt, err)
			}
			entries, err := os.ReadDir(old)
			storeMust(t, err)
			if len(entries) != 1 || entries[0].Name() != "intent.json" || string(storeRead(t, filepath.Join(old, "intent.json"))) != `"fixture"` {
				t.Fatal("invalid handle modified original operation")
			}
			if kind != "closed" {
				entries, err := os.ReadDir(op.Path())
				storeMust(t, err)
				if len(entries) != 1 || entries[0].Name() != "sentinel" || string(storeRead(t, filepath.Join(op.Path(), "sentinel"))) != "replacement" {
					t.Fatal("replacement operation touched")
				}
			}
			storeUnchanged(t, selected.Root.Path, fixtures)
		})
	}
}
