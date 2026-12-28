//go:build linux || darwin

package worktree

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
)

func TestPrivateWorkflowEngineRoots(t *testing.T) {
	for _, workflow := range []string{"attach", "track", "initialize"} {
		for _, policy := range []string{"same-engine", "callback", "callback-added", "callback-removed", "callback-replaced", "normalized"} {
			t.Run(workflow+"/"+policy, func(t *testing.T) {
				var root, target string
				var e Engine
				switch workflow {
				case "attach":
					root, e, _, _ = attachmentFixture(t)
					target = root
				case "track":
					root, target, e, _ = checkoutTrackFixture(t, false)
				case "initialize":
					root, e, _ = checkpointFixture(t)
					target = root
				}
				check := func(context.Context, Repository, Plan) error {
					t.Error("private workflow invoked fresh-create admission")
					return ErrStateBlocked
				}
				if policy != "same-engine" && policy != "callback-added" {
					e = e.WithCreateAdmission(check)
				}
				prepared := e
				if policy == "normalized" {
					prepared.StateRoot += "/."
					prepared.DataRoot += "/."
				}
				selection := detailsSelection(t, root, target)
				var apply func(Engine) (string, error)
				switch workflow {
				case "attach":
					p, err := prepared.PrepareCheckoutAttach(fixtureContext(t), selection)
					if err != nil {
						t.Fatal(err)
					}
					apply = func(engine Engine) (string, error) {
						r, err := engine.ApplyCheckoutAttach(fixtureContext(t), p)
						return r.Disposition, err
					}
				case "track":
					p, err := prepared.PrepareCheckoutTrack(fixtureContext(t), selection, "local/new.env")
					if err != nil {
						t.Fatal(err)
					}
					apply = func(engine Engine) (string, error) {
						r, err := engine.ApplyCheckoutTrack(fixtureContext(t), p)
						return r.Disposition, err
					}
				case "initialize":
					p, err := prepared.PreparePrivateStoreInitialize(fixtureContext(t), selection)
					if err != nil {
						t.Fatal(err)
					}
					apply = func(engine Engine) (string, error) {
						r, err := engine.ApplyPrivateStoreInitialize(fixtureContext(t), p)
						return r.Disposition, err
					}
				}
				switch policy {
				case "callback-added":
					e = e.WithCreateAdmission(check)
				case "callback-removed":
					e = e.WithCreateAdmission(nil)
				case "callback-replaced":
					e = e.WithCreateAdmission(func(context.Context, Repository, Plan) error {
						t.Error("private workflow invoked replacement admission")
						return ErrStateBlocked
					})
				case "normalized":
					e.StateRoot += "/."
					e.DataRoot += "/."
				}
				stateParent, dataParent := filepath.Dir(filepath.Clean(e.StateRoot)), filepath.Dir(filepath.Clean(e.DataRoot))
				before := removalAdmissionSnapshot(t, root, stateParent, dataParent)
				for _, foreignRoot := range []string{"state", "data"} {
					foreign := e
					if foreignRoot == "state" {
						foreign.StateRoot = filepath.Clean(e.StateRoot) + "-foreign"
					} else {
						foreign.DataRoot = filepath.Clean(e.DataRoot) + "-foreign"
					}
					if disposition, err := apply(foreign); !errors.Is(err, ErrStateBlocked) || disposition != "refused" {
						t.Fatalf("foreign %s root accepted: %s %v", foreignRoot, disposition, err)
					}
					removalAdmissionUnchanged(t, before, removalAdmissionSnapshot(t, root, stateParent, dataParent))
				}
				if disposition, err := apply(e); err != nil || disposition != "succeeded" {
					t.Fatalf("same roots refused: %s %v", disposition, err)
				}
				if disposition, err := apply(e); !errors.Is(err, ErrStateBlocked) || disposition != "refused" {
					t.Fatalf("consumed plan accepted: %s %v", disposition, err)
				}
			})
		}
	}
}
