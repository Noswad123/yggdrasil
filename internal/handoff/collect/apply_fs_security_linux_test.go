package collect

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/capture"
)

func TestApplyFSNativeSecurityPredicate(t *testing.T) {
	good := recoveryState{dev: 1, ino: 1, links: 1, size: 1, mode: unix.S_IFREG | 0600, uid: uint32(os.Geteuid())}
	for _, mode := range []uint32{0600, 0700, 0644, 0755} {
		st := good
		st.mode = unix.S_IFREG | mode
		if !applyFSRegular(st) {
			t.Fatalf("canonical mode %o refused", mode)
		}
	}
	for name, change := range map[string]func(*recoveryState){
		"owner":      func(s *recoveryState) { s.uid++ },
		"links":      func(s *recoveryState) { s.links = 2 },
		"zero-inode": func(s *recoveryState) { s.ino = 0 },
		"type":       func(s *recoveryState) { s.mode = unix.S_IFIFO | 0600 },
		"mode":       func(s *recoveryState) { s.mode = unix.S_IFREG | 0400 },
		"mixed-exec": func(s *recoveryState) { s.mode = unix.S_IFREG | 0744 },
		"setuid":     func(s *recoveryState) { s.mode |= unix.S_ISUID },
		"oversize":   func(s *recoveryState) { s.size = handoff.MaxFileBytes + 1 },
	} {
		t.Run(name, func(t *testing.T) {
			st := good
			change(&st)
			if applyFSRegular(st) {
				t.Fatal("unsafe metadata accepted")
			}
		})
	}
}

func TestApplyFSRootAndParentRefusals(t *testing.T) {
	root := applyFSFixtureRoot(t)
	steps := []ApplyStep{applyFSFixtureStep("new/a", handoff.Add, "", "add", "", handoff.Regular)}
	ref := applyFSFixtureRef(t, root)
	for name, bad := range map[string]capture.RootRef{
		"zero": {}, "identity": {Path: root, Identity: "1:1"}, "relative": {Path: "relative", Identity: ref.Identity},
		"unclean": {Path: root + "/.", Identity: ref.Identity}, "slash": {Path: "/", Identity: ref.Identity},
	} {
		t.Run(name, func(t *testing.T) {
			if _, _, err := applyFSPreflight(context.Background(), bad, steps); err == nil {
				t.Fatal("unsafe root accepted")
			}
		})
	}
	for _, kind := range []string{"symlink", "file", "fifo"} {
		t.Run(kind, func(t *testing.T) {
			root := applyFSFixtureRoot(t)
			p := filepath.Join(root, "new")
			var err error
			switch kind {
			case "symlink":
				err = os.Symlink(root, p)
			case "file":
				err = os.WriteFile(p, []byte("x"), 0600)
			case "fifo":
				err = unix.Mkfifo(p, 0600)
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err = applyFSPreflight(context.Background(), applyFSFixtureRef(t, root), steps); err == nil {
				t.Fatal("unsafe ancestor mistaken for absence")
			}
		})
	}
}

func TestApplyFSACLAndFlagsRefuseGlobally(t *testing.T) {
	for _, kind := range []string{"default-acl", "file-acl", "flags"} {
		t.Run(kind, func(t *testing.T) {
			root := applyFSFixtureRoot(t)
			applyFSFixtureWrite(t, root, "z", "old", 0644)
			p, r := applyFSFixturePlan(t, root, []ApplyStep{applyFSFixtureStep("a", handoff.Add, "", "add", "", handoff.Regular), applyFSFixtureStep("z", handoff.Modify, "old", "new", handoff.Regular, handoff.Regular)})
			r.files["a"], r.files["z"] = "add", "new"
			if kind == "flags" {
				f, err := os.Open(filepath.Join(root, "z"))
				if err != nil {
					t.Fatal(err)
				}
				flags, err := unix.IoctlGetInt(int(f.Fd()), unix.FS_IOC_GETFLAGS)
				if err != nil {
					_ = f.Close()
					t.Skipf("inode flags unavailable: %v", err)
				}
				// NODUMP is safe to set in a fixture, unsupported by apply, and
				// unlike immutable does not prevent framework cleanup.
				err = unix.IoctlSetPointerInt(int(f.Fd()), unix.FS_IOC_SETFLAGS, flags|0x40)
				ce := f.Close()
				if err != nil {
					t.Skipf("cannot set fixture flags: %v", err)
				}
				if ce != nil {
					t.Fatal(ce)
				}
			} else {
				// Linux POSIX ACL xattr ABI: version, then (tag,perm,id).
				// Include a named user and mask so the kernel retains the ACL.
				b := make([]byte, 4+5*8)
				binary.LittleEndian.PutUint32(b, 2)
				entries := [][3]uint32{{1, 6, ^uint32(0)}, {2, 4, uint32(os.Geteuid()) + 1}, {4, 4, ^uint32(0)}, {16, 4, ^uint32(0)}, {32, 4, ^uint32(0)}}
				for i, e := range entries {
					at := 4 + i*8
					binary.LittleEndian.PutUint16(b[at:], uint16(e[0]))
					binary.LittleEndian.PutUint16(b[at+2:], uint16(e[1]))
					binary.LittleEndian.PutUint32(b[at+4:], e[2])
				}
				name, target := "system.posix_acl_access", filepath.Join(root, "z")
				if kind == "default-acl" {
					name, target = "system.posix_acl_default", root
				}
				if err := unix.Setxattr(target, name, b, 0); err != nil {
					t.Skipf("fixture ACL unavailable: %v", err)
				}
			}
			var events []ApplyEvent
			got, err := applyFSMutateIO(context.Background(), p, r, applyFSFixtureRecord(&events), applyFSDefaultIO())
			if !errors.Is(err, ErrApplyMetadata) || got.Effects || len(events) != 0 {
				t.Fatalf("%+v %v callbacks %d", got, err, len(events))
			}
		})
	}
}

func TestApplyFSDirectoryNonsecurityXattrRemains(t *testing.T) {
	root := applyFSFixtureRoot(t)
	if err := unix.Setxattr(root, "user.apply-directory", []byte("retain"), 0); err != nil {
		t.Skipf("fixture xattr unavailable: %v", err)
	}
	p, r := applyFSFixturePlan(t, root, []ApplyStep{applyFSFixtureStep("a", handoff.Add, "", "add", "", handoff.Regular)})
	r.files["a"] = "add"
	var events []ApplyEvent
	if _, err := applyFSMutateIO(context.Background(), p, r, applyFSFixtureRecord(&events), applyFSDefaultIO()); err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 32)
	n, err := unix.Getxattr(root, "user.apply-directory", b)
	if err != nil || string(b[:n]) != "retain" {
		t.Fatalf("directory xattr %q %v", b, err)
	}
}

func TestApplyFSGroupPreservation(t *testing.T) {
	root := applyFSFixtureRoot(t)
	applyFSFixtureWrite(t, root, "a", "old", 0644)
	groups, err := os.Getgroups()
	if err != nil {
		t.Fatal(err)
	}
	gid := os.Getegid()
	for _, g := range groups {
		if g != gid {
			gid = g
			break
		}
	}
	if err := os.Chown(filepath.Join(root, "a"), -1, gid); err != nil {
		t.Skipf("cannot set owned fixture group: %v", err)
	}
	p, r := applyFSFixturePlan(t, root, []ApplyStep{applyFSFixtureStep("a", handoff.Modify, "old", "new", handoff.Regular, handoff.Regular)})
	r.files["a"] = "new"
	var events []ApplyEvent
	if _, err := applyFSMutateIO(context.Background(), p, r, applyFSFixtureRecord(&events), applyFSDefaultIO()); err != nil {
		t.Fatal(err)
	}
	var st unix.Stat_t
	if err := unix.Lstat(filepath.Join(root, "a"), &st); err != nil {
		t.Fatal(err)
	}
	if st.Gid != uint32(gid) || st.Mode&07777 != 0644 {
		t.Fatalf("group/privacy changed: %d %o", st.Gid, st.Mode)
	}
}

func TestApplyFSUnownedLeafRefusesBeforeEffects(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("fixture ownership change needs privilege")
	}
	root := applyFSFixtureRoot(t)
	applyFSFixtureWrite(t, root, "z", "old", 0600)
	p, r := applyFSFixturePlan(t, root, []ApplyStep{applyFSFixtureStep("a", handoff.Add, "", "add", "", handoff.Regular), applyFSFixtureStep("z", handoff.Modify, "old", "new", handoff.Regular, handoff.Regular)})
	r.files["a"], r.files["z"] = "add", "new"
	if err := os.Chown(filepath.Join(root, "z"), 1, -1); err != nil {
		t.Skipf("fixture chown unavailable: %v", err)
	}
	var events []ApplyEvent
	got, err := applyFSMutateIO(context.Background(), p, r, applyFSFixtureRecord(&events), applyFSDefaultIO())
	if !errors.Is(err, ErrApplyMetadata) || got.Effects || len(events) != 0 {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestApplyFSDeterministicStagesCannotBeTargets(t *testing.T) {
	for _, directory := range []bool{false, true} {
		t.Run(map[bool]string{false: "target", true: "directory"}[directory], func(t *testing.T) {
			root := applyFSFixtureRoot(t)
			stage := ".ygg-apply-11111111-1111-4111-8111-111111111111-000001"
			target := stage
			if directory {
				target += "/leaf"
			}
			p, r := applyFSFixturePlan(t, root, []ApplyStep{applyFSFixtureStep(target, handoff.Add, "", "x", "", handoff.Regular), applyFSFixtureStep("z", handoff.Add, "", "x", "", handoff.Regular)})
			r.files[target], r.files["z"] = "x", "x"
			var events []ApplyEvent
			got, err := applyFSMutateIO(context.Background(), p, r, applyFSFixtureRecord(&events), applyFSDefaultIO())
			if err == nil || got.Effects || len(events) != 0 {
				t.Fatalf("%+v %v events %d", got, err, len(events))
			}
		})
	}
}

func TestApplyFSNewDirectoryLateCollisionNeverAdopted(t *testing.T) {
	root := applyFSFixtureRoot(t)
	p, r := applyFSFixturePlan(t, root, []ApplyStep{applyFSFixtureStep("new/a", handoff.Add, "", "add", "", handoff.Regular)})
	r.files["new/a"] = "add"
	ops := applyFSDefaultIO()
	ops.checkpoint = func(phase, _ string) error {
		if phase == "before-mkdir" {
			return os.Mkdir(filepath.Join(root, "new"), 0700)
		}
		return nil
	}
	var events []ApplyEvent
	got, err := applyFSMutateIO(context.Background(), p, r, applyFSFixtureRecord(&events), ops)
	if err == nil || got.Paths[0].State != "not_attempted" || r.copyCalls != 0 {
		t.Fatalf("%+v %v", got, err)
	}
	names, err := os.ReadDir(filepath.Join(root, "new"))
	if err != nil || len(names) != 0 {
		t.Fatalf("late directory adopted: %v %v", names, err)
	}
}

func TestApplyFSReadOnlyRecoveryFailureBeforeEffects(t *testing.T) {
	root := applyFSFixtureRoot(t)
	p, r := applyFSFixturePlan(t, root, []ApplyStep{applyFSFixtureStep("a", handoff.Add, "", "add", "", handoff.Regular)})
	r.files["a"] = "add"
	r.verifyErr = io.ErrUnexpectedEOF
	var events []ApplyEvent
	got, err := applyFSMutateIO(context.Background(), p, r, applyFSFixtureRecord(&events), applyFSDefaultIO())
	if err == nil || got.Effects || len(events) != 0 || r.copyCalls != 0 {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestApplyFSCancelCopyAndPublication(t *testing.T) {
	for _, phase := range []string{"copy", "published"} {
		t.Run(phase, func(t *testing.T) {
			root := applyFSFixtureRoot(t)
			p, r := applyFSFixturePlan(t, root, []ApplyStep{applyFSFixtureStep("a", handoff.Add, "", "add", "", handoff.Regular), applyFSFixtureStep("b", handoff.Add, "", "next", "", handoff.Regular)})
			r.files["a"], r.files["b"] = "add", "next"
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if phase == "copy" {
				r.copy = func(_ context.Context, _ handoff.File, w io.Writer) error {
					_, err := io.WriteString(w, "add")
					cancel()
					return err
				}
			}
			var events []ApplyEvent
			got, err := applyFSMutateIO(ctx, p, r, func(e ApplyEvent) error {
				events = append(events, e)
				if phase == "published" && e.Kind == "published" {
					cancel()
				}
				return nil
			}, applyFSDefaultIO())
			if !errors.Is(err, context.Canceled) || !errors.Is(err, ErrApplyUnknown) || !got.Effects || got.Paths[1].State != "not_attempted" {
				t.Fatalf("%+v %v", got, err)
			}
			applyFSFixtureRead(t, root, applyFSStage(p, 0), "add", 0600)
			if phase == "published" {
				applyFSFixtureRead(t, root, "a", "add", 0600)
			}
		})
	}
}

func TestApplyFSUnboundReturnedMemberRefusesGlobally(t *testing.T) {
	root := applyFSFixtureRoot(t)
	p, r := applyFSFixturePlan(t, root, []ApplyStep{applyFSFixtureStep("a", handoff.Add, "", "add", "", handoff.Regular)})
	r.manifest.Files = []handoff.File{}
	var events []ApplyEvent
	got, err := applyFSMutateIO(context.Background(), p, r, applyFSFixtureRecord(&events), applyFSDefaultIO())
	if !errors.Is(err, ErrRecovery) || got.Effects || len(events) != 0 || r.copyCalls != 0 {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestApplyFSReadAndCloseFaultsDuringPreflight(t *testing.T) {
	for _, fault := range []string{"read", "close"} {
		t.Run(fault, func(t *testing.T) {
			root := applyFSFixtureRoot(t)
			applyFSFixtureWrite(t, root, "z", "old", 0600)
			p, r := applyFSFixturePlan(t, root, []ApplyStep{applyFSFixtureStep("a", handoff.Add, "", "add", "", handoff.Regular), applyFSFixtureStep("z", handoff.Modify, "old", "new", handoff.Regular, handoff.Regular)})
			r.files["a"], r.files["z"] = "add", "new"
			ops := applyFSDefaultIO()
			if fault == "read" {
				ops.read = func(*os.File, []byte) (int, error) { return 0, io.ErrUnexpectedEOF }
			} else {
				ops.close = func(f *os.File) error {
					err := f.Close()
					if f.Name() == "apply-data" {
						return errors.Join(err, io.ErrClosedPipe)
					}
					return err
				}
			}
			var events []ApplyEvent
			got, err := applyFSMutateIO(context.Background(), p, r, applyFSFixtureRecord(&events), ops)
			if err == nil || got.Effects || len(events) != 0 || r.copyCalls != 0 {
				t.Fatalf("%+v %v", got, err)
			}
			applyFSFixtureRead(t, root, "z", "old", 0600)
		})
	}
}

func TestApplyFSNamedReplacementBeforeBytes(t *testing.T) {
	for _, kind := range []string{"leaf-symlink", "leaf-fifo", "leaf-equal-bytes", "root", "parent"} {
		t.Run(kind, func(t *testing.T) {
			base := applyFSFixtureRoot(t)
			root := filepath.Join(base, "source")
			if err := os.Mkdir(root, 0700); err != nil {
				t.Fatal(err)
			}
			applyFSFixtureWrite(t, root, "sub/a", "old", 0600)
			p, r := applyFSFixturePlan(t, root, []ApplyStep{applyFSFixtureStep("sub/a", handoff.Modify, "old", "new", handoff.Regular, handoff.Regular)})
			r.files["sub/a"] = "new"
			ops := applyFSDefaultIO()
			fired, reads := false, 0
			ops.read = func(f *os.File, b []byte) (int, error) { reads++; return f.Read(b) }
			ops.checkpoint = func(phase, pth string) error {
				if fired || phase != "before-read" || pth != "sub/a" {
					return nil
				}
				fired = true
				leaf := filepath.Join(root, "sub/a")
				switch kind {
				case "root":
					return os.Rename(root, root+"-moved")
				case "parent":
					return os.Rename(filepath.Dir(leaf), filepath.Join(root, "moved-sub"))
				default:
					if err := os.Rename(leaf, leaf+"-preserved"); err != nil {
						return err
					}
					if kind == "leaf-symlink" {
						return os.Symlink("a-preserved", leaf)
					}
					if kind == "leaf-fifo" {
						return unix.Mkfifo(leaf, 0600)
					}
					return os.WriteFile(leaf, []byte("old"), 0600)
				}
			}
			var events []ApplyEvent
			got, err := applyFSMutateIO(context.Background(), p, r, applyFSFixtureRecord(&events), ops)
			if err == nil || !fired || reads != 0 || got.Effects || len(events) != 0 {
				t.Fatalf("%+v %v fired %v reads %d events %d", got, err, fired, reads, len(events))
			}
		})
	}
}

func TestApplyFSParentNameListingCap(t *testing.T) {
	root := applyFSFixtureRoot(t)
	// Hardlinks keep this bounded fixture small; unrelated leaf contents are
	// never opened by the backend, so their security metadata is immaterial.
	applyFSFixtureWrite(t, root, "seed", "opaque", 0600)
	for i := 0; i < handoff.MaxFiles; i++ {
		if err := os.Link(filepath.Join(root, "seed"), filepath.Join(root, fmt.Sprintf("entry-%05d", i))); err != nil {
			t.Fatal(err)
		}
	}
	steps := []ApplyStep{applyFSFixtureStep("requested", handoff.Add, "", "x", "", handoff.Regular)}
	if _, _, err := applyFSPreflight(context.Background(), applyFSFixtureRef(t, root), steps); !errors.Is(err, handoff.ErrLimitExceeded) {
		t.Fatalf("unbounded parent accepted: %v", err)
	}
}

func TestApplyFSFullNativeBaselineAndBoundParentNames(t *testing.T) {
	root := applyFSFixtureRoot(t)
	applyFSFixtureWrite(t, root, "a", "old", 0600)
	steps := []ApplyStep{applyFSFixtureStep("a", handoff.Modify, "old", "new", handoff.Regular, handoff.Regular)}
	p, _ := applyFSFixturePlan(t, root, steps)
	// Equal bytes and executable intent do not erase a changed native baseline.
	if err := os.Chmod(filepath.Join(root, "a"), 0644); err != nil {
		t.Fatal(err)
	}
	bindings, _, err := applyFSPreflight(context.Background(), p.Source, steps)
	if err != nil {
		t.Fatal(err)
	}
	if reflect.DeepEqual(bindings, p.Bindings) {
		t.Fatal("native mode/ctime omitted from binding")
	}
	// Depth is bounded before opening thousands of ancestors or allocating FDs.
	deep := strings.Repeat("d/", handoff.MaxPathDepth) + "a"
	if _, _, err := applyFSPreflight(context.Background(), p.Source, []ApplyStep{applyFSFixtureStep(deep, handoff.Add, "", "x", "", handoff.Regular)}); err == nil {
		t.Fatal("overdepth accepted")
	}
}

func TestApplyFSUnwritableReceiverRefusesGlobally(t *testing.T) {
	for _, action := range []string{"add", "modify", "delete", "mode", "new-directory"} {
		t.Run(action, func(t *testing.T) {
			root := applyFSFixtureRoot(t)
			receiver := filepath.Join(root, "z")
			if err := os.Mkdir(receiver, 0700); err != nil {
				t.Fatal(err)
			}
			step := applyFSFixtureStep("z/b", handoff.Add, "", "new", "", handoff.Regular)
			switch action {
			case "modify", "delete", "mode":
				applyFSFixtureWrite(t, root, "z/b", "old", 0600)
				step = applyFSFixtureStep("z/b", handoff.Modify, "old", "new", handoff.Regular, handoff.Regular)
				if action == "delete" {
					step = applyFSFixtureStep("z/b", handoff.Delete, "old", "", handoff.Regular, "")
				} else if action == "mode" {
					step = applyFSFixtureStep("z/b", handoff.Modify, "old", "old", handoff.Regular, handoff.Executable)
				}
			case "new-directory":
				step = applyFSFixtureStep("z/new/b", handoff.Add, "", "new", "", handoff.Regular)
			}
			steps := []ApplyStep{applyFSFixtureStep("a", handoff.Add, "", "add", "", handoff.Regular), step}
			p, r := applyFSFixturePlan(t, root, steps)
			r.files["a"] = "add"
			if step.After != nil {
				r.files[step.Path] = "new"
				if action == "mode" {
					r.files[step.Path] = "old"
				}
			}
			before := applyFSFixtureSnapshot(t, root)
			t.Cleanup(func() {
				if err := os.Chmod(receiver, 0700); err != nil {
					t.Errorf("restore receiver permissions: %v", err)
				}
			})
			if err := os.Chmod(receiver, 0500); err != nil {
				t.Fatal(err)
			}
			if _, _, err := applyFSPreflight(context.Background(), p.Source, p.Steps); !errors.Is(err, ErrApplyMetadata) {
				t.Fatalf("unwritable receiver accepted by preflight: %v", err)
			}
			var events []ApplyEvent
			got, err := applyFSMutateIO(context.Background(), p, r, applyFSFixtureRecord(&events), applyFSDefaultIO())
			if !errors.Is(err, ErrApplyMetadata) || got.Effects || len(events) != 0 || r.copyCalls != 0 {
				t.Fatalf("global refusal: %+v %v events %d copies %d", got, err, len(events), r.copyCalls)
			}
			for _, row := range append(append([]ApplyPathResult{}, got.Paths...), got.Directories...) {
				if row.State != "not_attempted" {
					t.Fatalf("attempted source mutation: %+v", row)
				}
			}
			st, err := os.Lstat(receiver)
			if err != nil || st.Mode().Perm() != 0500 {
				t.Fatalf("receiver permissions repaired: %v %v", st, err)
			}
			if err := os.Chmod(receiver, 0700); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(before, applyFSFixtureSnapshot(t, root)) {
				t.Fatal("global refusal changed source")
			}
		})
	}
}

func TestApplyFSReadOnlyTraversalAncestorAllowed(t *testing.T) {
	root := applyFSFixtureRoot(t)
	applyFSFixtureWrite(t, root, "z/receiver/keep", "old", 0600)
	ancestor := filepath.Join(root, "z")
	t.Cleanup(func() {
		if err := os.Chmod(ancestor, 0700); err != nil {
			t.Errorf("restore traversal permissions: %v", err)
		}
	})
	if err := os.Chmod(ancestor, 0500); err != nil {
		t.Fatal(err)
	}
	p, r := applyFSFixturePlan(t, root, []ApplyStep{applyFSFixtureStep("z/receiver/new", handoff.Add, "", "new", "", handoff.Regular)})
	r.files["z/receiver/new"] = "new"
	var events []ApplyEvent
	got, err := applyFSMutateIO(context.Background(), p, r, applyFSFixtureRecord(&events), applyFSDefaultIO())
	if err != nil || !got.Effects || got.Paths[0].State != "applied" {
		t.Fatalf("traversal-only ancestor refused: %+v %v", got, err)
	}
	if err := os.Chmod(ancestor, 0700); err != nil {
		t.Fatal(err)
	}
	applyFSFixtureRead(t, root, "z/receiver/new", "new", 0600)
	applyFSFixtureRead(t, root, "z/receiver/keep", "old", 0600)
}

func TestApplyFSRealRetainedRecovery(t *testing.T) {
	// Validate storage before the shared fixture allocates its owned trees. That
	// fixture performs no Git calls: its index/provenance metadata is opaque.
	_ = applyFSFixtureRoot(t)
	in, deps := recoveryOpenFixture(t, "clean")
	r := recoveryOpenMust(t, in, deps)
	original := applyFSFixtureSnapshot(t, in.Profile.SourceDir)
	before, after := map[string]handoff.File{}, map[string]handoff.File{}
	for _, f := range r.Baseline().Files {
		before[f.Path] = f
	}
	for _, f := range r.Manifest().Files {
		after[f.Path] = f
	}
	steps := []ApplyStep{}
	for _, change := range r.Collection().Changes {
		s := ApplyStep{Path: change.Path, Action: change.Action}
		if f, ok := before[s.Path]; ok {
			v := f
			s.Before = &v
		}
		if f, ok := after[s.Path]; ok {
			v := f
			s.After = &v
		}
		steps = append(steps, s)
	}
	p := ApplyPlan{OperationID: in.OperationID, Source: applyFSFixtureRef(t, in.LocalReady.WorktreePath), Steps: steps, Recovery: r.Ref()}
	if p.Source.Path != r.Checkout().Path || p.Source.Path == in.Profile.SourceDir {
		t.Fatal("apply source must be the local checkout, not the original source")
	}
	var err error
	p.Bindings, p.Directories, err = applyFSPreflight(context.Background(), p.Source, p.Steps)
	if err != nil {
		t.Fatal(err)
	}
	var events []ApplyEvent
	got, err := applyFSMutate(context.Background(), p, r, applyFSFixtureRecord(&events))
	if err != nil || !got.Effects {
		t.Fatalf("%+v %v", got, err)
	}
	for _, f := range r.Manifest().Files {
		data, err := os.ReadFile(filepath.Join(p.Source.Path, f.Path))
		if err != nil || handoff.VerifyContent(f, data) != nil {
			t.Fatalf("returned file %s: %v", f.Path, err)
		}
		st, err := os.Lstat(filepath.Join(p.Source.Path, f.Path))
		if err != nil {
			t.Fatal(err)
		}
		mode := handoff.Regular
		if st.Mode()&0111 != 0 {
			mode = handoff.Executable
		}
		if mode != f.Mode {
			t.Fatalf("checkout executable intent %s: got %s want %s", f.Path, mode, f.Mode)
		}
	}
	for _, step := range steps {
		if step.Action == handoff.Delete {
			if _, err := os.Lstat(filepath.Join(p.Source.Path, step.Path)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("checkout deletion %s: %v", step.Path, err)
			}
		}
	}
	if !reflect.DeepEqual(original, applyFSFixtureSnapshot(t, in.Profile.SourceDir)) {
		t.Fatal("apply changed original source names, contents or modes")
	}
	if err := r.Verify(context.Background()); err != nil {
		t.Fatalf("apply changed recovery: %v", err)
	}
}
