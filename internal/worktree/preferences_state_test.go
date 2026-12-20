//go:build linux || darwin

package worktree

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func presentationReview(t *testing.T, e Engine, source, text string, refs ...string) PreferencesReview {
	t.Helper()
	o, err := e.ReadPresentationPreferences(fixtureContext(t), source)
	if err != nil {
		t.Fatal(err)
	}
	r, err := e.ReviewPresentationPreferences(fixtureContext(t), o, []byte(text), refs)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func savePreferences(t *testing.T, e Engine, r PreferencesReview, initialized bool) {
	t.Helper()
	result, err := e.SavePreferences(fixtureContext(t), r)
	if err != nil || result.Publication != PublishedSynced || result.NamespaceInitialized != initialized {
		t.Fatalf("save: %+v %v", result, err)
	}
}

func TestPreferencesReviewProvenanceBindsOriginalObservation(t *testing.T) {
	rootA, eA, storageA, _ := placementFixture(t)
	rootB, eB, storageB, _ := placementFixture(t)
	beforeA, beforeB := fixtureFiles(t, storageA), fixtureFiles(t, storageB)
	placementA, err := eA.ReadPlacementPreferences(fixtureContext(t), rootA)
	if err != nil {
		t.Fatal(err)
	}
	placementB, err := eB.ReadPlacementPreferences(fixtureContext(t), rootB)
	if err != nil {
		t.Fatal(err)
	}
	presentationA, err := eA.ReadPresentationPreferences(fixtureContext(t), rootA)
	if err != nil {
		t.Fatal(err)
	}
	presentationB, err := eB.ReadPresentationPreferences(fixtureContext(t), rootB)
	if err != nil {
		t.Fatal(err)
	}
	placementReviewA, err := eA.ReviewPlacementPreferences(fixtureContext(t), placementA, "")
	if err != nil {
		t.Fatal(err)
	}
	placementReviewB, err := eB.ReviewPlacementPreferences(fixtureContext(t), placementB, "")
	if err != nil {
		t.Fatal(err)
	}
	presentationReviewA, err := eA.ReviewPresentationPreferences(fixtureContext(t), presentationA, []byte(`{"version":1}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	presentationReviewB, err := eB.ReviewPresentationPreferences(fixtureContext(t), presentationB, []byte(`{"version":1}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !placementA.Expected().Absent || !presentationA.Expected().Absent ||
		!reflect.DeepEqual(placementReviewA.Expected(), placementReviewB.Expected()) ||
		!reflect.DeepEqual(presentationReviewA.Expected(), presentationReviewB.Expected()) ||
		placementReviewA.RootChoice() != placementReviewB.RootChoice() ||
		!bytes.Equal(placementReviewA.ProposedBytes(), placementReviewB.ProposedBytes()) ||
		!bytes.Equal(presentationReviewA.ProposedBytes(), presentationReviewB.ProposedBytes()) {
		t.Fatal("fixture must have indistinguishable absent expectations and proposals")
	}
	if !placementReviewA.MatchesPlacementObservation(placementA) || !placementReviewB.MatchesPlacementObservation(placementB) ||
		!presentationReviewA.MatchesPresentationObservation(presentationA) || !presentationReviewB.MatchesPresentationObservation(presentationB) {
		t.Fatal("original observation rejected")
	}
	if placementReviewA.MatchesPlacementObservation(placementB) || placementReviewB.MatchesPlacementObservation(placementA) ||
		presentationReviewA.MatchesPresentationObservation(presentationB) || presentationReviewB.MatchesPresentationObservation(presentationA) {
		t.Fatal("equal public metadata granted cross-repository authority")
	}
	placementCopy, presentationCopy := placementA, presentationA
	placementReviewCopy, presentationReviewCopy := placementReviewA, presentationReviewA
	if !placementReviewCopy.MatchesPlacementObservation(placementCopy) || !presentationReviewCopy.MatchesPresentationObservation(presentationCopy) {
		t.Fatal("value copies lost original provenance")
	}
	freshPlacement, err := eA.ReadPlacementPreferences(fixtureContext(t), rootA)
	if err != nil {
		t.Fatal(err)
	}
	freshPresentation, err := eA.ReadPresentationPreferences(fixtureContext(t), rootA)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(freshPlacement.Expected(), placementA.Expected()) || !reflect.DeepEqual(freshPresentation.Expected(), presentationA.Expected()) {
		t.Fatal("fresh reads unexpectedly changed public expectations")
	}
	if placementReviewA.MatchesPlacementObservation(freshPlacement) || presentationReviewA.MatchesPresentationObservation(freshPresentation) {
		t.Fatal("fresh equivalent observation accepted without review")
	}
	checkpointUnchanged(t, storageA, beforeA)
	checkpointUnchanged(t, storageB, beforeB)
}

func TestPreferencesReviewProvenanceRejectsWrongKindZeroAndMetadataClones(t *testing.T) {
	scope := &preferencesScope{
		placement:    PreferencesExpected{State: StateFile{Identity: "placement", Data: []byte(`{"version":1}`)}},
		presentation: PreferencesExpected{State: StateFile{Identity: "presentation", Data: []byte(`{"version":1}`)}},
	}
	placement := PlacementObservation{scope: scope}
	presentation := PreferencesObservation{scope: scope}
	placementReview := PreferencesReview{scope: scope, kind: placementPreferencesLeaf}
	presentationReview := PreferencesReview{scope: scope, kind: presentationPreferencesLeaf}
	if placementReview.MatchesPresentationObservation(presentation) || presentationReview.MatchesPlacementObservation(placement) {
		t.Fatal("wrong document kind matched despite sharing scope")
	}
	for _, review := range []PreferencesReview{{}, {kind: placementPreferencesLeaf}, {kind: presentationPreferencesLeaf}, placementReview, presentationReview} {
		if review.MatchesPlacementObservation(PlacementObservation{}) || review.MatchesPresentationObservation(PreferencesObservation{}) {
			t.Fatal("zero observation matched")
		}
	}
	for _, review := range []PreferencesReview{{}, {kind: placementPreferencesLeaf}, {kind: presentationPreferencesLeaf}} {
		if review.MatchesPlacementObservation(placement) || review.MatchesPresentationObservation(presentation) {
			t.Fatal("zero-scope review matched")
		}
	}
	for _, expected := range []PreferencesExpected{placement.Expected(), presentation.Expected(), placementReview.Expected(), presentationReview.Expected()} {
		expected.Absent = true
		expected.State.Identity = "forged"
		expected.State.Data[0] = '!'
	}
	if placement.Expected().Absent || presentation.Expected().Absent ||
		placementReview.Expected().State.Identity != "placement" || presentationReview.Expected().State.Identity != "presentation" ||
		placement.Expected().State.Data[0] != '{' || presentation.Expected().State.Data[0] != '{' ||
		!placementReview.MatchesPlacementObservation(placement) || !presentationReview.MatchesPresentationObservation(presentation) {
		t.Fatal("expected-state clones mutated observation or provenance")
	}
	copyScope := *scope
	if placementReview.MatchesPlacementObservation(PlacementObservation{scope: &copyScope}) ||
		presentationReview.MatchesPresentationObservation(PreferencesObservation{scope: &copyScope}) {
		t.Fatal("equivalent scope metadata forged provenance")
	}
}

func TestPreferencesAbsentReadReviewNoEffectsAndFirstSaveMetadataOnly(t *testing.T) {
	root, e, storage, s := placementFixture(t)
	beforeRepo, beforeState := fixtureFiles(t, root), fixtureFiles(t, storage)
	p, err := e.ReadPlacementPreferences(fixtureContext(t), root)
	if err != nil || !p.Expected().Absent || p.WorktreeRoot() != "" {
		t.Fatal("placement absence lost", err)
	}
	if _, err := e.ReviewPlacementPreferences(fixtureContext(t), p, ""); err != nil {
		t.Fatal(err)
	}
	o, err := e.ReadPresentationPreferences(fixtureContext(t), root)
	if err != nil || !o.Expected().Absent || o.Bytes() != nil {
		t.Fatal("presentation absence lost", err)
	}
	data := []byte(`{"version":1,"opaque":{"value":"original"}}`)
	refs := []string{preferencesSourceRef(s)} // Main has no lifecycle UUID.
	r, err := e.ReviewPresentationPreferences(fixtureContext(t), o, data, refs)
	if err != nil {
		t.Fatal(err)
	}
	data[0], refs[0] = '!', "changed"
	copyBytes, copyRefs := r.ProposedBytes(), r.TouchedRefs()
	copyBytes[0], copyRefs[0] = '!', "changed again"
	if r.ProposedBytes()[0] != '{' || r.TouchedRefs()[0] != preferencesSourceRef(s) {
		t.Fatal("review aliases caller data")
	}
	checkpointUnchanged(t, root, beforeRepo)
	checkpointUnchanged(t, storage, beforeState)
	savePreferences(t, e, r, true)
	ns, err := ObserveNamespace(fixtureContext(t), e, root)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(filepath.Join(ns.Root, "operations"))
	if err != nil || len(entries) != 0 {
		t.Fatal("preferences initialized a ledger/registry", err)
	}
	createAbsent(t, e.DataRoot, filepath.Join(ns.Root, "preferences.json"), filepath.Join(s.Repository.CommonDir, ownerLockName))
	read, err := e.ReadPresentationPreferences(fixtureContext(t), root)
	if err != nil || read.Expected().Absent || !bytes.Equal(read.Bytes(), r.ProposedBytes()) {
		t.Fatal("saved bytes unavailable", err)
	}
	read.Bytes()[0] = '!'
	copyExpected := read.Expected()
	copyExpected.State.Data[0] = '!'
	if read.Bytes()[0] != '{' || read.Expected().State.Data[0] != '{' {
		t.Fatal("observation exposes mutable bytes")
	}
	beforeRepo, beforeState = fixtureFiles(t, root), fixtureFiles(t, storage)
	if result, err := e.SavePreferences(fixtureContext(t), r); err == nil || result.Publication != NotPublished || result.NamespaceInitialized {
		t.Fatal("review automatically replayed against a new baseline", result, err)
	}
	checkpointUnchanged(t, root, beforeRepo)
	checkpointUnchanged(t, storage, beforeState)
}

func TestPreferencesSeedAndIndependentDocuments(t *testing.T) {
	root, e, _, s := placementFixture(t)
	path := placementWrite(t, e, s, `{"version":1}`+" \n")
	seed, err := readPrivateFile(path, maxPlacementPreferencesBytes)
	if err != nil {
		t.Fatal(err)
	}
	id, err := privateDirectory(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	r := presentationReview(t, e, root, `{"version":1,"stale_entries":{"retained":"unchanged"}}`)
	savePreferences(t, e, r, true)
	after, err := readPrivateFile(path, maxPlacementPreferencesBytes)
	if err != nil || !sameStateFile(seed, after) {
		t.Fatal("UI save replaced seed", err)
	}
	ns, err := ObserveNamespace(fixtureContext(t), e, root)
	if err != nil || ns.RootIdentity != id {
		t.Fatal("seed directory adopted by replacement", err)
	}
	ui, err := readNamespaceLeaf(ns, presentationPreferencesLeaf, "")
	if err != nil {
		t.Fatal(err)
	}
	p, err := e.ReadPlacementPreferences(fixtureContext(t), root)
	if err != nil {
		t.Fatal(err)
	}
	clear, err := e.ReviewPlacementPreferences(fixtureContext(t), p, "")
	if err != nil {
		t.Fatal(err)
	}
	savePreferences(t, e, clear, false)
	currentUI, err := readNamespaceLeaf(ns, presentationPreferencesLeaf, "")
	if err != nil || !sameStateFile(ui, currentUI) {
		t.Fatal("placement save touched UI document", err)
	}
	currentPlacement, err := readNamespaceLeaf(ns, placementPreferencesLeaf, "")
	if err != nil || string(currentPlacement.Data) != "{\"version\":1}\n" {
		t.Fatal("clear did not publish explicit sibling default", err)
	}
}

func TestPreferencesStaleOrUnsafeReviewRefusesWithoutWrites(t *testing.T) {
	for _, change := range []string{"bytes", "inode", "symlink", "hardlink", "version", "unknown-root-entry", "source-marker", "ancestor", "competing-root"} {
		t.Run(change, func(t *testing.T) {
			root, e, storage, s := placementFixture(t)
			savePreferences(t, e, presentationReview(t, e, root, `{"version":1}`), true)
			r := presentationReview(t, e, root, `{"version":1,"new":true}`, preferencesSourceRef(s))
			path := filepath.Join(e.StateRoot, s.Repository.ID, "ui-preferences.json")
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			switch change {
			case "bytes":
				createWrite(t, path, `{"version":1,"foreign":true}`, 0600)
			case "inode":
				must(os.Rename(path, filepath.Join(storage, "saved-ui")))
				createWrite(t, path, `{"version":1}`, 0600)
			case "symlink":
				other := filepath.Join(storage, "saved-ui")
				must(os.Rename(path, other))
				must(os.Symlink(other, path))
			case "hardlink":
				must(os.Link(path, filepath.Join(storage, "saved-ui")))
			case "version":
				createWrite(t, path, `{"version":2}`, 0600)
			case "unknown-root-entry":
				// Fifth entry must not be hidden by bounded ReadDir.
				placementWrite(t, e, s, `{"version":1}`)
				createWrite(t, filepath.Join(filepath.Dir(path), "unknown"), "preserve", 0600)
			case "source-marker":
				must(os.Rename(filepath.Join(root, ".git"), filepath.Join(root, ".git-retained")))
			case "ancestor":
				must(os.Rename(e.StateRoot, filepath.Join(storage, "retained-state")))
				must(os.Mkdir(e.StateRoot, 0700))
			case "competing-root":
				e.StateRoot = filepath.Join(storage, "other-state")
			}
			beforeRepo, beforeState := fixtureFiles(t, root), fixtureFiles(t, storage)
			result, err := e.SavePreferences(fixtureContext(t), r)
			if err == nil || result.Publication != NotPublished || result.NamespaceInitialized {
				t.Fatal("stale/unsafe observation accepted", result, err)
			}
			checkpointUnchanged(t, root, beforeRepo)
			checkpointUnchanged(t, storage, beforeState)
		})
	}
}

func TestPreferencesGenericDocumentBoundary(t *testing.T) {
	root, e, storage, _ := placementFixture(t)
	o, err := e.ReadPresentationPreferences(fixtureContext(t), root)
	if err != nil {
		t.Fatal(err)
	}
	beforeRepo, beforeState := fixtureFiles(t, root), fixtureFiles(t, storage)
	for _, text := range []string{"", `{}`, `null`, `[]`, `{"Version":1}`, `{"version":2}`, `{"version":null}`, `{"version":"1"}`, `{"version":1,"version":1}`, `{"version":1} {}`, `{"version":1,"a":{"x":1,"x":2}}`, `{"version":1,"x":"\ud800"}`, `{"version":1}` + strings.Repeat(" ", MaxUIPreferencesBytes)} {
		if _, err := e.ReviewPresentationPreferences(fixtureContext(t), o, []byte(text), nil); err == nil {
			t.Fatalf("accepted invalid root document %q", text)
		}
	}
	text := `{"version":1}`
	text += strings.Repeat(" ", MaxUIPreferencesBytes-len(text))
	if _, err := e.ReviewPresentationPreferences(fixtureContext(t), o, []byte(text), nil); err != nil {
		t.Fatal("exact UI byte boundary refused", err)
	}
	checkpointUnchanged(t, root, beforeRepo)
	checkpointUnchanged(t, storage, beforeState)
}

func TestPreferencesGitRefsDoNotRequireLifecycleRegistration(t *testing.T) {
	root, e, storage, _ := placementFixture(t)
	linked := filepath.Join(storage, "ordinary-linked")
	fixtureGit(t, root, "worktree", "add", "-b", "ordinary-linked", linked)
	s, err := Discover(fixtureContext(t), root)
	if err != nil {
		t.Fatal(err)
	}
	var refs []string
	for _, c := range s.Checkouts {
		if c.CheckoutID != nil {
			t.Fatal("fixture unexpectedly lifecycle registered")
		}
		refs = append(refs, c.CheckoutRef)
	}
	r := presentationReview(t, e, root, `{"version":1}`, refs...)
	if err := os.Rename(linked, filepath.Join(storage, "retained-linked")); err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, root, "worktree", "remove", "--force", linked)
	beforeRepo, beforeState := fixtureFiles(t, root), fixtureFiles(t, storage)
	if result, err := e.SavePreferences(fixtureContext(t), r); err == nil || result.Publication != NotPublished {
		t.Fatal("missing Git registered ref accepted", result, err)
	}
	checkpointUnchanged(t, root, beforeRepo)
	checkpointUnchanged(t, storage, beforeState)
	fixtureGit(t, root, "worktree", "add", linked, "ordinary-linked")
	beforeRepo, beforeState = fixtureFiles(t, root), fixtureFiles(t, storage)
	if result, err := e.SavePreferences(fixtureContext(t), r); err == nil || result.Publication != NotPublished {
		t.Fatal("replaced same-path/branch ref adopted", result, err)
	}
	checkpointUnchanged(t, root, beforeRepo)
	checkpointUnchanged(t, storage, beforeState)
	current, err := Discover(fixtureContext(t), root)
	if err != nil {
		t.Fatal(err)
	}
	refs = nil
	for _, c := range current.Checkouts {
		refs = append(refs, c.CheckoutRef)
	}
	fresh := presentationReview(t, e, root, `{"version":1}`, refs...)
	savePreferences(t, e, fresh, true)
}

func TestPreferencesFirstSaveRacesNeverAdoptLateSeed(t *testing.T) {
	for _, change := range []string{"empty", "placement", "ui-only", "source"} {
		t.Run(change, func(t *testing.T) {
			root, e, _, s := placementFixture(t)
			r := presentationReview(t, e, root, `{"version":1}`)
			hooks := secureIOHooks{fileSync: func(f *os.File) error {
				if filepath.Base(f.Name()) == ownerLockName {
					switch change {
					case "empty", "ui-only":
						dir := filepath.Join(e.StateRoot, s.Repository.ID)
						if err := os.MkdirAll(dir, 0700); err != nil {
							t.Fatal(err)
						}
						if change == "ui-only" {
							createWrite(t, filepath.Join(dir, "ui-preferences.json"), `{"version":1}`, 0600)
						}
					case "placement":
						placementWrite(t, e, s, `{"version":1}`)
					case "source":
						if err := os.Rename(filepath.Join(root, ".git"), filepath.Join(root, ".retained-git")); err != nil {
							t.Fatal(err)
						}
					}
				}
				return f.Sync()
			}}
			result, err := e.savePreferencesWithHooks(fixtureContext(t), r, hooks)
			if err == nil || result.Publication != NotPublished || result.NamespaceInitialized {
				t.Fatal("late seed/source adopted", result, err)
			}
			createAbsent(t, filepath.Join(e.StateRoot, s.Repository.ID, "namespace.json"), filepath.Join(e.StateRoot, s.Repository.ID, "operations"), filepath.Join(s.Repository.CommonDir, ownerPinName))
		})
	}
}

func TestPreferencesPublicationFailuresAreHonestAndRetainFence(t *testing.T) {
	for _, boundary := range []string{"lock", "manifest", "pin", "staging", "publish", "cleanup", "operations-sync", "root-sync", "close"} {
		t.Run(boundary, func(t *testing.T) {
			root, e, _, s := placementFixture(t)
			r := presentationReview(t, e, root, `{"version":1}`)
			injected := errors.New("preference publication failure")
			published := false
			hooks := secureIOHooks{
				fileSync: func(f *os.File) error {
					name := filepath.Base(f.Name())
					if boundary == "lock" && name == ownerLockName || boundary == "manifest" && name == "namespace.json" || boundary == "pin" && name == ownerPinName || boundary == "staging" && strings.HasPrefix(name, ".write-") {
						return injected
					}
					return f.Sync()
				},
				publish: func(temp, target string, replace bool) error {
					if filepath.Dir(temp) != filepath.Join(e.StateRoot, s.Repository.ID, "operations") || filepath.Base(target) != "ui-preferences.json" {
						t.Fatal("wrong fixed leaf/staging directory")
					}
					if err := publishPrivate(temp, target, replace); err != nil {
						return err
					}
					published = true
					if boundary == "publish" {
						return injected
					}
					return nil
				},
				cleanup: func(temp string) error {
					if boundary == "cleanup" {
						return injected
					}
					return os.Remove(temp)
				},
				dirSync: func(dir string) error {
					if published {
						if boundary == "operations-sync" && filepath.Base(dir) == "operations" || boundary == "root-sync" && dir == filepath.Join(e.StateRoot, s.Repository.ID) {
							return injected
						}
					}
					return syncDirectory(dir)
				},
			}
			if boundary == "close" {
				hooks.unlock = func(string) error { return injected }
			}
			result, err := e.savePreferencesWithHooks(fixtureContext(t), r, hooks)
			want := NotPublished
			if published {
				want = PublishedUnconfirmed
			}
			if boundary == "close" {
				want = PublishedSynced
			}
			if err == nil || result.Publication != want || result.NamespaceInitialized != (boundary != "lock") {
				t.Fatal("dishonest failure result", result, err, want)
			}
			lock, lockErr := observedLock(s.Repository.CommonDir)
			if lockErr != nil || lock.Identity == "" {
				t.Fatal("uncertain failure released writer fence", lockErr)
			}
			if _, err := e.SavePreferences(fixtureContext(t), r); err == nil {
				t.Fatal("uncertain save auto-retried")
			}
		})
	}
}

func TestPreferencesBothReservationsMigrationDoesNotStrandLegacySlots(t *testing.T) {
	root, e, o, l := arc47Owner(t)
	registry := NewRegistry(o)
	reg, err := registry.Ensure()
	if err != nil {
		t.Fatal(err)
	}
	intent, plan := arc47Plan(t, root, e, checkpointOperationID)
	pending := arc47Prepare(t, l, intent, plan)
	// These are 959 reserved 64 KiB slots, not 959 files padded to that size.
	// Actual controls fit the old spare 32 KiB, but exceed the new zero slack.
	for i := 1; i < 959; i++ {
		r := pending
		r.OperationID = fmt.Sprintf("%08x-1111-4111-8111-111111111111", i)
		r.Plan.OperationID = r.OperationID
		r.Plan.Digest, err = planDigest(r.Plan)
		if err != nil {
			t.Fatal(err)
		}
		r.Status, r.Phases.Git.State, r.WorkerEpoch = "complete", "failed", o.Epoch()
		if err := validateReceipt(o.ns, r, r.OperationID); err != nil {
			t.Fatal(err)
		}
		data, err := marshalState(r)
		if err != nil {
			t.Fatal(err)
		}
		createWrite(t, filepath.Join(o.ns.Root, "operations", r.OperationID+".json"), string(data)+"\n", 0600)
	}
	_, _, records, _, err := readRegistryScope(o.ns)
	if err != nil || len(records) != 959 {
		t.Fatal("legacy slots not readable", len(records), err)
	}
	control := int64(len(o.manifest.Data) + len(o.pin.Data) + 37)
	if fits, err := existingPreferencesReservationFits(o.ns, 959, 1, control); err != nil || !fits {
		t.Fatal("legacy existing reservation stranded", err)
	}
	if err := registry.reserve(reg, records, ""); err != nil {
		t.Fatal("existing registry reservation stranded", err)
	}
	if err := registry.reserve(reg, records, reconciliationAttemptA); err != ErrCapacityExceeded {
		t.Fatal("new registry reservation omitted UI reserve", err)
	}
	if err := l.capacity(records); err != ErrCapacityExceeded {
		t.Fatal("new ledger reservation omitted UI reserve", err)
	}
	if _, err := readJoinedOperationScope(o.ns, o.repo, pending.OperationID); err != nil {
		t.Fatal("existing reconciliation stranded", err)
	}
	ticket, _ := arc47Begin(t, l, pending, "git")
	final := arc47Finish(t, l, ticket, "failed")
	if final.Status != "complete" {
		t.Fatal("legacy finalization stranded")
	}
	if err := o.Close(); err != nil {
		t.Fatal(err)
	}
	r := presentationReview(t, e, root, `{"version":1}`)
	before := fixtureFiles(t, o.ns.Root)
	result, err := e.SavePreferences(fixtureContext(t), r)
	if err != ErrCapacityExceeded || result.Publication != NotPublished || result.NamespaceInitialized {
		t.Fatal("first UI save stranded legacy namespace", result, err)
	}
	checkpointUnchanged(t, o.ns.Root, before)
	createAbsent(t, filepath.Join(o.ns.Root, "ui-preferences.json"), filepath.Join(o.repo.CommonDir, ownerLockName))
	file, err := readNamespaceReceipt(o.ns, pending.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	got, err := decodeReceipt(o.ns, pending.OperationID, file)
	if err != nil || !reflect.DeepEqual(got, final) {
		t.Fatal("capacity refusal changed final receipt", err)
	}
}

func TestPreferencesExistingReservationChargesUIOnlyWhenPresent(t *testing.T) {
	_, _, o := kernelOwner(t)
	const controls = MaxReceiptBytes - maxPlacementPreferencesBytes
	if fits, err := existingPreferencesReservationFits(o.ns, 959, MaxActiveRecords, controls); err != nil || !fits {
		t.Fatal("UI absence lost legacy reservation", err)
	}
	createWrite(t, filepath.Join(o.ns.Root, "ui-preferences.json"), `{"version":1}`, 0600)
	if fits, err := existingPreferencesReservationFits(o.ns, 959, MaxActiveRecords, controls); err != nil || fits {
		t.Fatal("UI presence did not charge full fixed reserve", err)
	}
	if fits, err := existingPreferencesReservationFits(o.ns, 959, MaxActiveRecords, 0); err != nil || !fits {
		t.Fatal("UI presence refused exact new boundary", err)
	}
}

func TestPreferencesReadAndReviewRejectStaleSourceAndUnknownVersions(t *testing.T) {
	root, e, storage, s := placementFixture(t)
	o, err := e.ReadPresentationPreferences(fixtureContext(t), root)
	if err != nil {
		t.Fatal(err)
	}
	placementWrite(t, e, s, `{"version":1}`)
	beforeRepo, beforeState := fixtureFiles(t, root), fixtureFiles(t, storage)
	if _, err := e.ReviewPresentationPreferences(fixtureContext(t), o, []byte(`{"version":1}`), nil); err == nil {
		t.Fatal("review adopted late seed baseline")
	}
	checkpointUnchanged(t, root, beforeRepo)
	checkpointUnchanged(t, storage, beforeState)
	savePreferences(t, e, presentationReview(t, e, root, `{"version":1}`), true)
	createWrite(t, filepath.Join(e.StateRoot, s.Repository.ID, "ui-preferences.json"), `{"version":99}`, 0600)
	beforeRepo, beforeState = fixtureFiles(t, root), fixtureFiles(t, storage)
	if _, err := e.ReadPresentationPreferences(fixtureContext(t), root); err == nil {
		t.Fatal("unsupported UI root exposed for overwrite")
	}
	checkpointUnchanged(t, root, beforeRepo)
	checkpointUnchanged(t, storage, beforeState)
}

func TestPreferencesStagingCannotAdoptForeignBytesOrIdentity(t *testing.T) {
	for _, change := range []string{"bytes", "inode", "symlink"} {
		t.Run(change, func(t *testing.T) {
			root, e, storage, s := placementFixture(t)
			savePreferences(t, e, presentationReview(t, e, root, `{"version":1}`), true)
			r := presentationReview(t, e, root, `{"version":1,"edited":true}`)
			path := filepath.Join(e.StateRoot, s.Repository.ID, "ui-preferences.json")
			var foreign StateFile
			hooks := secureIOHooks{fileSync: func(f *os.File) error {
				if strings.HasPrefix(filepath.Base(f.Name()), ".write-") {
					switch change {
					case "bytes":
						createWrite(t, path, `{"version":1,"foreign":true}`, 0600)
					case "inode", "symlink":
						saved := filepath.Join(storage, "retained-ui")
						if err := os.Rename(path, saved); err != nil {
							t.Fatal(err)
						}
						if change == "inode" {
							createWrite(t, path, `{"version":1}`, 0600)
						} else if err := os.Symlink(saved, path); err != nil {
							t.Fatal(err)
						}
					}
					if change != "symlink" {
						var err error
						foreign, err = readPrivateFile(path, MaxUIPreferencesBytes)
						if err != nil {
							t.Fatal(err)
						}
					}
				}
				return f.Sync()
			}}
			result, err := e.savePreferencesWithHooks(fixtureContext(t), r, hooks)
			if err == nil || result.Publication != NotPublished || result.NamespaceInitialized {
				t.Fatal("staged write adopted foreign baseline", result, err)
			}
			if change == "symlink" {
				if st, err := os.Lstat(path); err != nil || st.Mode()&os.ModeSymlink == 0 {
					t.Fatal("foreign symlink overwritten", err)
				}
				if lock, err := observedLock(s.Repository.CommonDir); err != nil || lock.Identity == "" {
					t.Fatal("unsafe staging failure dropped fence", err)
				}
			} else {
				current, err := readPrivateFile(path, MaxUIPreferencesBytes)
				if err != nil || !sameStateFile(foreign, current) {
					t.Fatal("foreign file overwritten", err)
				}
				createAbsent(t, filepath.Join(s.Repository.CommonDir, ownerLockName))
			}
			entries, err := os.ReadDir(filepath.Dir(path))
			if err != nil {
				t.Fatal(err)
			}
			for _, entry := range entries {
				if strings.HasPrefix(entry.Name(), ".write-") {
					t.Fatal("temporary created in owned namespace root")
				}
			}
		})
	}
}

func TestPreferencesNamespaceOwnsPhysicalUIBoundaryNotUISemantics(t *testing.T) {
	for _, change := range []string{"opaque", "exact", "oversize", "mode", "directory"} {
		t.Run(change, func(t *testing.T) {
			root, e, o := kernelOwner(t)
			if err := o.Close(); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(o.ns.Root, "ui-preferences.json")
			text := "not UI JSON"
			switch change {
			case "exact":
				text = strings.Repeat("x", MaxUIPreferencesBytes)
			case "oversize":
				text = strings.Repeat("x", MaxUIPreferencesBytes+1)
			}
			createWrite(t, path, text, 0600)
			if change == "mode" {
				if err := os.Chmod(path, 0644); err != nil {
					t.Fatal(err)
				}
			}
			if change == "directory" {
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(path, 0700); err != nil {
					t.Fatal(err)
				}
			}
			_, err := ObserveNamespace(fixtureContext(t), e, root)
			if change == "opaque" || change == "exact" {
				if err != nil {
					t.Fatal("ownership parsed UI semantics", err)
				}
				if _, err := e.ReadPresentationPreferences(fixtureContext(t), root); err == nil {
					t.Fatal("generic document boundary accepted non-JSON")
				}
			} else if err != ErrStateBlocked {
				t.Fatal("ownership ignored unsafe UI leaf", err)
			}
		})
	}
}
