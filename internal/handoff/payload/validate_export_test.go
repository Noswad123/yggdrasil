//go:build linux || darwin

package payload

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"yggdrasil/internal/handoff"
)

// Observe only the tiny owned fixture; parent validation supplies disk TMPDIR.
func validateExportSnapshot(t *testing.T, root string) map[string]string {
	t.Helper()
	state := make(map[string]string)
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		value := info.Mode().String() + info.ModTime().String()
		if !entry.IsDir() {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			value += string(data)
		}
		state[path] = value
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return state
}

func TestValidateExportValidDoesNotConsume(t *testing.T) {
	for _, empty := range []bool{false, true} {
		f := newExportFixture(t, empty)
		r := f.inspect(t)
		a := f.approval(t, r)
		before := validateExportSnapshot(t, f.root)
		for i := 0; i < 3; i++ {
			if err := r.ValidateExport(a); err != nil {
				t.Fatal(err)
			}
		}
		if r.used || len(r.state.owned) != 4 {
			t.Fatal("validation consumed handle or closed descriptors")
		}
		if !reflect.DeepEqual(before, validateExportSnapshot(t, f.root)) {
			t.Fatal("validation emitted output or changed source records")
		}
		if err := r.Export(context.Background(), io.Discard, a); err != nil {
			t.Fatal("validation prevented later export", err)
		}
	}
}

func TestValidateExportNilAndConsumedHandles(t *testing.T) {
	var absent *Retained
	if err := absent.ValidateExport(ExportApproval{}); !errors.Is(err, ErrExportState) {
		t.Fatal("nil receiver", err)
	}
	for _, used := range []string{"closed", "exported"} {
		t.Run(used, func(t *testing.T) {
			f := newExportFixture(t, false)
			r := f.inspect(t)
			a := f.approval(t, r)
			if used == "closed" {
				if err := r.Close(); err != nil {
					t.Fatal(err)
				}
			} else if err := r.Export(context.Background(), io.Discard, a); err != nil {
				t.Fatal(err)
			}
			before := validateExportSnapshot(t, f.root)
			if err := r.ValidateExport(a); !errors.Is(err, ErrExportState) {
				t.Fatal(err)
			}
			if len(r.state.owned) != 0 || !reflect.DeepEqual(before, validateExportSnapshot(t, f.root)) {
				t.Error("consumed validation reopened handles or changed source")
			}
		})
	}
}

func TestValidateExportRejectsGrantsWithoutConsuming(t *testing.T) {
	for _, kind := range []string{"unbound", "wrong-handle", "confirmed", "quiescent", "acknowledged", "root-path", "root-identity", "operation", "workspace", "incarnation", "policy", "manifest", "source-approved", "source-digest", "paths", "nil-paths"} {
		t.Run(kind, func(t *testing.T) {
			f := newExportFixture(t, false)
			r := f.inspect(t)
			good := f.approval(t, r)
			bad := good
			bad.Source.Paths = append([]string{}, good.Source.Paths...)
			switch kind {
			case "unbound":
				bad.inspection = nil
			case "wrong-handle":
				bad = f.approval(t, f.inspect(t))
			case "confirmed":
				bad.Confirmed = false
			case "quiescent":
				bad.Quiescent = false
			case "acknowledged":
				bad.AcknowledgedLocalStart = false
			case "root-path":
				bad.RootRef.Path += "-other"
			case "root-identity":
				bad.RootRef.Identity = strings.Repeat("f", 64)
			case "operation":
				bad.Expected.OperationID = "44444444-4444-4444-8444-444444444444"
			case "workspace":
				bad.Expected.WorkspaceID = "44444444-4444-4444-8444-444444444444"
			case "incarnation":
				bad.Expected.Incarnation = "44444444-4444-4444-8444-444444444444"
			case "policy":
				bad.Expected.PolicyDigest = strings.Repeat("b", 64)
			case "manifest":
				bad.Expected.ManifestDigest = strings.Repeat("b", 64)
			case "source-approved":
				bad.Source.Approved = false
			case "source-digest":
				bad.Source.Digest = strings.Repeat("b", 64)
			case "paths":
				bad.Source.Paths[0] = "another"
			case "nil-paths":
				bad.Source.Paths = nil
			}
			before := validateExportSnapshot(t, f.root)
			want := ErrExportApproval
			if kind == "nil-paths" {
				want = handoff.ErrInvalidManifest
			}
			if err := r.ValidateExport(bad); !errors.Is(err, want) {
				t.Fatal("invalid grant accepted or misclassified", err)
			}
			if r.used || len(r.state.owned) != 4 {
				t.Fatal("invalid validation consumed source")
			}
			for file := range r.state.owned {
				if _, err := file.Stat(); err != nil {
					t.Fatal("validation closed owned descriptor", err)
				}
			}
			if err := r.ValidateExport(good); err != nil {
				t.Fatal("invalid grant poisoned valid grant", err)
			}
			if !reflect.DeepEqual(before, validateExportSnapshot(t, f.root)) {
				t.Error("validation emitted output or changed source")
			}
		})
	}
}
