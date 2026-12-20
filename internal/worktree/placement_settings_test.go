//go:build linux || darwin

package worktree

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPlacementSettingsReviewAndSaveNeverCreatePlacementRoot(t *testing.T) {
	root, e, storage, s := placementFixture(t)
	choice := filepath.Join(storage, "future-worktrees")
	o, err := e.ReadPlacementPreferences(fixtureContext(t), root)
	if err != nil {
		t.Fatal(err)
	}
	beforeRepo, beforeState := fixtureFiles(t, root), fixtureFiles(t, storage)
	r, err := e.ReviewPlacementPreferences(fixtureContext(t), o, choice)
	if err != nil || r.RootChoice() != choice {
		t.Fatal("review lost original semantic choice", err)
	}
	checkpointUnchanged(t, root, beforeRepo)
	checkpointUnchanged(t, storage, beforeState)
	savePreferences(t, e, r, true)
	createAbsent(t, choice, e.DataRoot, filepath.Join(e.StateRoot, s.Repository.ID, "ui-preferences.json"))
	got, err := e.ReadPlacementPreferences(fixtureContext(t), root)
	if err != nil || got.WorktreeRoot() != choice || got.Expected().Absent {
		t.Fatal("placement round trip", err)
	}
	copy := got.Expected()
	copy.State.Data[0] = '!'
	if got.Expected().State.Data[0] != '{' {
		t.Fatal("placement observation is mutable")
	}
	params := CreateParams{BranchMode: "new", Branch: "future"}
	path, err := e.createPlacementPath(s, params, "future")
	if err != nil || path != filepath.Join(choice, filepath.Base(root), "future") {
		t.Fatal("existing create decoder diverged", path, err)
	}
}

func TestPlacementSettingsMalformedOrUnsupportedNeverOverwritten(t *testing.T) {
	for _, text := range []string{`{"version":2}`, `{"version":1,"extra":true}`, `{"version":1,"worktree_root":null}`, `{"version":1,"worktree_root":""}`, `{"version":1,broken`} {
		t.Run(text, func(t *testing.T) {
			root, e, storage, s := placementFixture(t)
			placementWrite(t, e, s, text)
			beforeRepo, beforeState := fixtureFiles(t, root), fixtureFiles(t, storage)
			if _, err := e.ReadPlacementPreferences(fixtureContext(t), root); err == nil {
				t.Fatal("malformed placement exposed for overwrite")
			}
			ui := presentationReview(t, e, root, `{"version":1}`)
			if result, err := e.SavePreferences(fixtureContext(t), ui); err == nil || result.Publication != NotPublished || result.NamespaceInitialized {
				t.Fatal("invalid placement-only seed initialized", result, err)
			}
			checkpointUnchanged(t, root, beforeRepo)
			checkpointUnchanged(t, storage, beforeState)
		})
	}
}

func TestPlacementSettingsChoicesBoundedAndProtected(t *testing.T) {
	root, e, storage, s := placementFixture(t)
	o, err := e.ReadPlacementPreferences(fixtureContext(t), root)
	if err != nil {
		t.Fatal(err)
	}
	beforeRepo, beforeState := fixtureFiles(t, root), fixtureFiles(t, storage)
	for _, choice := range []string{"relative", "/bad\x00path", "/" + strings.Repeat("x", MaxPathBytes), root, filepath.Dir(root), filepath.Join(root, "inside"), e.StateRoot, e.DataRoot, s.Repository.CommonDir} {
		if _, err := e.ReviewPlacementPreferences(fixtureContext(t), o, choice); err == nil {
			t.Fatalf("unsafe choice accepted %q", choice)
		}
	}
	checkpointUnchanged(t, root, beforeRepo)
	checkpointUnchanged(t, storage, beforeState)
}

func TestPlacementSettingsPhysicalRootChoiceStaleBeforeSave(t *testing.T) {
	for _, change := range []string{"symlink-target", "ancestor-replacement"} {
		t.Run(change, func(t *testing.T) {
			root, e, storage, _ := placementFixture(t)
			parent := filepath.Join(storage, "preferred-parent")
			if err := os.Mkdir(parent, 0700); err != nil {
				t.Fatal(err)
			}
			choice := filepath.Join(parent, "future")
			if change == "symlink-target" {
				choice = filepath.Join(storage, "preferred-link")
				if err := os.Symlink(parent, choice); err != nil {
					t.Fatal(err)
				}
			}
			o, err := e.ReadPlacementPreferences(fixtureContext(t), root)
			if err != nil {
				t.Fatal(err)
			}
			r, err := e.ReviewPlacementPreferences(fixtureContext(t), o, choice)
			if err != nil {
				t.Fatal(err)
			}
			if change == "symlink-target" {
				if err := os.Remove(choice); err != nil {
					t.Fatal(err)
				}
				different := filepath.Join(storage, "different")
				if err := os.Mkdir(different, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(different, choice); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := os.Rename(parent, parent+"-retained"); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(parent, 0700); err != nil {
					t.Fatal(err)
				}
			}
			beforeRepo, beforeState := fixtureFiles(t, root), fixtureFiles(t, storage)
			result, err := e.SavePreferences(fixtureContext(t), r)
			if err == nil || result.Publication != NotPublished || result.NamespaceInitialized {
				t.Fatal("changed placement root adopted", result, err)
			}
			checkpointUnchanged(t, root, beforeRepo)
			checkpointUnchanged(t, storage, beforeState)
		})
	}
}
