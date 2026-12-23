//go:build linux || darwin

package send

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"yggdrasil/internal/handoff/start"
)

type storedInputs struct {
	in                              Inputs
	base, profile, ready, transport string
}

func newStoredInputs(t *testing.T) storedInputs {
	t.Helper()
	s := storedInputs{base: testTempDir(t)}
	s.in = testInputs(s.base)
	s.in.Transport.HomeDir = filepath.Join(s.base, "home-must-not-exist")
	s.profile = filepath.Join(s.base, "profile.json")
	s.ready = filepath.Join(s.base, "ready.json")
	s.transport = filepath.Join(s.base, "transport.json")
	s.write(t)
	return s
}

func (s storedInputs) write(t *testing.T) {
	t.Helper()
	testWrite(t, s.profile, testJSON(t, s.in.Profile))
	testWrite(t, s.ready, testReadyEnvelope(t, s.in.LocalReady))
	testWrite(t, s.transport, testJSON(t, s.in.Transport))
}

func (s storedInputs) load() (Inputs, error) {
	return LoadInputs(s.profile, s.in.Transport.Machine, s.in.OperationID, s.in.AttemptID, s.ready, s.transport)
}

func TestLoadInputsOnlyExplicitFilesWithNoArtifactOrRootCreation(t *testing.T) {
	s := newStoredInputs(t)
	before := testSnapshot(t, s.base)
	got, err := s.load()
	if err != nil || !reflect.DeepEqual(got, s.in) {
		t.Fatal("explicit inputs did not load", err)
	}
	if !reflect.DeepEqual(before, testSnapshot(t, s.base)) {
		t.Fatal("loading wrote files or created roots")
	}
	for _, name := range append(protectedRoots(s.in), s.in.Transport.HomeDir, s.in.Transport.SSHPath, s.in.LocalReady.OperationPath) {
		if _, err := os.Lstat(name); !os.IsNotExist(err) {
			t.Fatal("load required or created an unapproved artifact/root", name, err)
		}
	}
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	pf, err := filepath.Rel(cwd, s.profile)
	if err != nil {
		t.Fatal(err)
	}
	rf, err := filepath.Rel(cwd, s.ready)
	if err != nil {
		t.Fatal(err)
	}
	tf, err := filepath.Rel(cwd, s.transport)
	if err != nil {
		t.Fatal(err)
	}
	got, err = LoadInputs(pf, s.in.Transport.Machine, s.in.OperationID, s.in.AttemptID, rf, tf)
	if err != nil || !reflect.DeepEqual(got, s.in) {
		t.Fatal("explicit relative filenames were not converted to absolute", err)
	}
	got.Profile.Policy.Paths[0] = "changed"
	got.LocalReady.PayloadReceipt.Bytes = 1
	again, err := s.load()
	if err != nil || !reflect.DeepEqual(again, s.in) {
		t.Fatal("loads alias each other", err)
	}
}

func TestLoadInputsResolvedV2SelectionAndExactMachine(t *testing.T) {
	s := newStoredInputs(t)
	p := s.in.Profile
	other := p.Remote
	other.SSHHost = "other-machine"
	other.Root = "/synthetic/other-remote"
	selected := start.SelectionProfile{Contract: start.SelectionProfileContract, Version: start.SelectionProfileVersion, ID: p.ID, Revision: p.Revision,
		SourceDir: p.SourceDir, WorktreeParent: p.WorktreeParent, OperationRoot: p.OperationRoot, LifecycleStateRoot: p.LifecycleStateRoot, LifecycleDataRoot: p.LifecycleDataRoot,
		Destinations: []start.Remote{p.Remote, other}, Policy: p.Policy}
	testWrite(t, s.profile, testJSON(t, selected))
	got, err := s.load()
	if err != nil || !reflect.DeepEqual(got.Profile, p) {
		t.Fatal("resolved v2 selection changed internal profile", err)
	}
	s.in.Profile.Remote = other
	s.in.Transport.Machine = other.SSHHost
	testWrite(t, s.transport, testJSON(t, s.in.Transport))
	got, err = s.load()
	if err != nil || !reflect.DeepEqual(got.Profile, s.in.Profile) {
		t.Fatal("second explicit v2 selection failed", err)
	}
	for _, machine := range []string{"", "missing-machine", "OTHER-MACHINE", "user@other-machine", "-Fconfig"} {
		got, err := LoadInputs(s.profile, machine, s.in.OperationID, s.in.AttemptID, s.ready, s.transport)
		if err == nil || !reflect.DeepEqual(got, Inputs{}) || strings.Contains(err.Error(), s.base) {
			t.Fatal("invalid machine accepted or error leaked paths", err)
		}
	}
	// A v1 profile also requires the send command's explicit exact selector.
	s.write(t)
	if _, err := LoadInputs(s.profile, "synthetic-host", s.in.OperationID, s.in.AttemptID, s.ready, s.transport); !errors.Is(err, start.ErrMachine) {
		t.Fatal("v1 selected-machine mismatch lost classification", err)
	}
}

func TestLoadInputsConfigRequiresAllFieldsIncludingEmptyAuthSocket(t *testing.T) {
	s := newStoredInputs(t)
	var object map[string]any
	if err := json.Unmarshal(testJSON(t, s.in.Transport), &object); err != nil {
		t.Fatal(err)
	}
	keys := make([]string, 0, len(object))
	for key := range object {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		original := object[key]
		for _, kind := range []string{"missing", "null", "case-alias"} {
			t.Run(key+"/"+kind, func(t *testing.T) {
				switch kind {
				case "missing":
					delete(object, key)
				case "null":
					object[key] = nil
				case "case-alias":
					delete(object, key)
					object[strings.ToUpper(key)] = original
				}
				data := testJSON(t, object)
				delete(object, strings.ToUpper(key))
				object[key] = original
				testWrite(t, s.transport, data)
				if got, err := s.load(); err == nil || !reflect.DeepEqual(got, Inputs{}) {
					t.Fatal("incomplete config accepted", err)
				}
			})
		}
	}
	valid := testJSON(t, s.in.Transport)
	for name, data := range map[string][]byte{
		"unknown":           append([]byte(`{"command":"exec",`), valid[1:]...),
		"duplicate":         append([]byte(`{"version":1,`), valid[1:]...),
		"duplicate-escaped": append([]byte(`{"\u0076ersion":1,`), valid[1:]...),
		"trailing":          append(append([]byte{}, valid...), []byte(" {}")...),
		"lossy-key":         append([]byte(`{"\ud800":false,`), valid[1:]...),
		"invalid-utf8":      append([]byte{'{', '"', 0xff, '"', ':', '0', ','}, valid[1:]...),
		"fraction":          bytes.Replace(valid, []byte(`"version":1`), []byte(`"version":1.0`), 1),
		"wrong-machine":     bytes.Replace(valid, []byte(`"machine":"synthetic-host"`), []byte(`"machine":"other"`), 1),
	} {
		t.Run(name, func(t *testing.T) {
			testWrite(t, s.transport, data)
			if got, err := s.load(); err == nil || !reflect.DeepEqual(got, Inputs{}) {
				t.Fatal("malformed closed config accepted", err)
			}
		})
	}
	for _, slot := range []string{"transport", "ready"} {
		t.Run(slot+"/bounds", func(t *testing.T) {
			s.write(t)
			name, data, limit := s.transport, valid, MaxConfigBytes
			if slot == "ready" {
				name = s.ready
				data = testReadyEnvelope(t, s.in.LocalReady)
				limit = start.MaxPreviewBytes
			}
			padded := append(append([]byte{}, data...), bytes.Repeat([]byte(" "), limit-len(data))...)
			testWrite(t, name, padded)
			if _, err := s.load(); err != nil {
				t.Fatal("exact input byte cap rejected", err)
			}
			testWrite(t, name, append(padded, ' '))
			if got, err := s.load(); err == nil || !reflect.DeepEqual(got, Inputs{}) {
				t.Fatal("input byte cap ignored", err)
			}
		})
	}
}

func TestLoadInputsRejectsUncertainSavedReadyAndPlainResults(t *testing.T) {
	s := newStoredInputs(t)
	for _, kind := range []string{"plain", "historical", "unknown", "git-unknown", "payload-unknown", "lifecycle-unknown", "receipt-missing", "error-envelope", "false-omitted", "empty-optional", "wrong-operation", "trailing"} {
		t.Run(kind, func(t *testing.T) {
			r := SnapshotInputs(s.in).LocalReady
			switch kind {
			case "historical":
				r.LifecycleHistorical = true
			case "unknown":
				r.Disposition = "unknown"
			case "git-unknown":
				r.Git = "unknown"
			case "payload-unknown":
				r.Payload = "unknown"
			case "lifecycle-unknown":
				r.LifecycleDisposition = "unknown"
			case "receipt-missing":
				r.PayloadReceipt = nil
			case "wrong-operation":
				r.OperationID = testOther
			}
			data := testReadyEnvelope(t, r)
			switch kind {
			case "plain":
				data = testJSON(t, r)
			case "error-envelope":
				data = bytes.Replace(data, []byte(`"error":null`), []byte(`"error":{"code":"uncertain"}`), 1)
			case "false-omitted":
				data = bytes.Replace(data, []byte(`"lifecycle_historical":false,`), nil, 1)
			case "empty-optional":
				data = bytes.Replace(data, []byte(`"git":"succeeded"`), []byte(`"lifecycle_error_code":"","git":"succeeded"`), 1)
			case "trailing":
				data = append(data, []byte(" {}")...)
			}
			testWrite(t, s.ready, data)
			if got, err := s.load(); err == nil || !reflect.DeepEqual(got, Inputs{}) || strings.Contains(err.Error(), s.base) {
				t.Fatal("uncertain ready accepted or path leaked", err)
			}
		})
	}
}

func TestAllExternalFilesRejectUnsafeAcquisition(t *testing.T) {
	for _, slot := range []string{"profile", "ready", "transport", "review"} {
		for _, kind := range []string{"symlink", "parent-symlink", "hardlink", "directory", "fifo", "group-write", "world-write", "sticky", "oversize", "missing"} {
			t.Run(slot+"/"+kind, func(t *testing.T) {
				s := newStoredInputs(t)
				name := map[string]string{"profile": s.profile, "ready": s.ready, "transport": s.transport, "review": filepath.Join(s.base, "saved-review.json")}[slot]
				if slot == "review" {
					testWrite(t, name, testJSON(t, testReview(t, s.in)))
				}
				original := name
				switch kind {
				case "symlink":
					name = filepath.Join(s.base, "file-alias")
					if err := os.Symlink(original, name); err != nil {
						t.Fatal(err)
					}
				case "parent-symlink":
					alias := filepath.Join(s.base, "parent-alias")
					if err := os.Symlink(s.base, alias); err != nil {
						t.Fatal(err)
					}
					name = filepath.Join(alias, filepath.Base(original))
				case "hardlink":
					if err := os.Link(name, filepath.Join(s.base, "second-link")); err != nil {
						t.Fatal(err)
					}
				case "directory", "fifo", "missing":
					if err := os.Remove(name); err != nil {
						t.Fatal(err)
					}
					if kind == "directory" {
						if err := os.Mkdir(name, 0700); err != nil {
							t.Fatal(err)
						}
					}
					if kind == "fifo" {
						if err := unix.Mkfifo(name, 0600); err != nil {
							t.Fatal(err)
						}
					}
				case "group-write":
					if err := os.Chmod(name, 0620); err != nil {
						t.Fatal(err)
					}
				case "world-write":
					if err := os.Chmod(name, 0602); err != nil {
						t.Fatal(err)
					}
				case "sticky":
					if err := os.Chmod(name, 0600|os.ModeSticky); err != nil {
						t.Fatal(err)
					}
				case "oversize":
					limit := MaxConfigBytes
					if slot == "ready" {
						limit = start.MaxPreviewBytes
					}
					if slot == "review" {
						limit = MaxReviewBytes
					}
					testWrite(t, name, bytes.Repeat([]byte(" "), limit+1))
				}
				if slot == "review" {
					got, err := LoadReview(name, s.in)
					if err == nil || !reflect.DeepEqual(got, Review{}) || strings.Contains(err.Error(), s.base) {
						t.Fatal("unsafe review acquisition accepted or path leaked", err)
					}
				} else {
					switch slot {
					case "profile":
						s.profile = name
					case "ready":
						s.ready = name
					case "transport":
						s.transport = name
					}
					got, err := s.load()
					if err == nil || !reflect.DeepEqual(got, Inputs{}) || strings.Contains(err.Error(), s.base) {
						t.Fatal("unsafe input acquisition accepted or path leaked", err)
					}
				}
			})
		}
	}
}

func TestExternalFilesExcludedFromEveryProtectedRoot(t *testing.T) {
	for _, slot := range []string{"profile", "ready", "transport", "review"} {
		for rootIndex := 0; rootIndex < 7; rootIndex++ {
			t.Run(slot+"/"+string(rune('0'+rootIndex)), func(t *testing.T) {
				s := newStoredInputs(t)
				root := protectedRoots(s.in)[rootIndex]
				if err := os.Mkdir(root, 0700); err != nil {
					t.Fatal(err)
				}
				name := filepath.Join(root, "forbidden.json")
				switch slot {
				case "profile":
					s.profile = name
				case "ready":
					s.ready = name
				case "transport":
					s.transport = name
				case "review":
					testWrite(t, name, testCLIEnvelope(t, testReview(t, s.in)))
				}
				if slot == "review" {
					if got, err := LoadReview(name, s.in); err == nil || !reflect.DeepEqual(got, Review{}) {
						t.Fatal("review in protected root accepted", err)
					}
				} else {
					s.write(t)
					if got, err := s.load(); err == nil || !reflect.DeepEqual(got, Inputs{}) {
						t.Fatal("input in protected root accepted", err)
					}
				}
			})
		}
	}
	// Portable aliases must not bypass the location predicate, even on Linux.
	in := testInputs("/synthetic/Case")
	for _, root := range protectedRoots(in) {
		if external(strings.ToUpper(root)+"/file.json", protectedRoots(in)) {
			t.Fatal("case alias escaped protected roots")
		}
	}
	if external("/synthetic/Cafe\u0301/file.json", []string{"/synthetic/Caf\u00e9"}) {
		t.Fatal("Unicode alias escaped protected roots")
	}
}

func TestLoadReviewPlainOrCLIEnvelopeIsOfflineAndReadOnly(t *testing.T) {
	s := newStoredInputs(t)
	r := testReview(t, s.in)
	name := filepath.Join(s.base, "review.json")
	for _, data := range [][]byte{testJSON(t, r), testCLIEnvelope(t, r)} {
		testWrite(t, name, data)
		before := testSnapshot(t, s.base)
		got, err := LoadReview(name, s.in)
		if err != nil || !reflect.DeepEqual(got, r) {
			t.Fatal("external saved review rejected", err)
		}
		if !reflect.DeepEqual(before, testSnapshot(t, s.base)) {
			t.Fatal("review loading wrote artifacts")
		}
	}
	for _, name := range []string{"", filepath.Join(s.base, "missing-review.json")} {
		if got, err := LoadReview(name, s.in); err == nil || !reflect.DeepEqual(got, Review{}) {
			t.Fatal("missing explicit review accepted", err)
		}
	}
}

type testFileInfo struct {
	os.FileInfo
	stat *syscall.Stat_t
}

func (i testFileInfo) Sys() any { return i.stat }

func TestSafeFileOwnerLinksAndMetadataIdentity(t *testing.T) {
	dir := testTempDir(t)
	name := filepath.Join(dir, "safe.json")
	testWrite(t, name, []byte("{}"))
	before, err := os.Lstat(name)
	if err != nil {
		t.Fatal(err)
	}
	if !safeFile(before) || !sameFile(before, before) {
		t.Fatal("safe regular input refused")
	}
	for _, kind := range []string{"owner", "links"} {
		s := *before.Sys().(*syscall.Stat_t)
		if kind == "owner" {
			s.Uid++
		} else {
			s.Nlink = 2
		}
		if safeFile(testFileInfo{FileInfo: before, stat: &s}) {
			t.Fatal("unsafe ownership/link count accepted", kind)
		}
	}
	if safeFile(nil) || sameFile(nil, before) {
		t.Fatal("missing metadata accepted")
	}
	if err := os.Chmod(name, 0640); err != nil {
		t.Fatal(err)
	}
	changed, err := os.Lstat(name)
	if err != nil {
		t.Fatal(err)
	}
	if !safeFile(changed) || sameFile(before, changed) {
		t.Fatal("metadata mode drift not detected")
	}
	if err := os.Chmod(name, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(name, time.Unix(100, 0), time.Unix(100, 0)); err != nil {
		t.Fatal(err)
	}
	changed, err = os.Lstat(name)
	if err != nil {
		t.Fatal(err)
	}
	if sameFile(before, changed) {
		t.Fatal("mtime drift not detected")
	}
	if err := os.Rename(name, filepath.Join(dir, "old.json")); err != nil {
		t.Fatal(err)
	}
	testWrite(t, name, []byte("{}"))
	replaced, err := os.Lstat(name)
	if err != nil {
		t.Fatal(err)
	}
	if sameFile(before, replaced) {
		t.Fatal("inode replacement not detected")
	}
}
