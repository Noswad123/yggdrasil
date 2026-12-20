package worktree

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"time"
)

// PreferencesExpected distinguishes absence from a physically observed file.
// State is an owned copy, not a mutable handle into an observation or review.
type PreferencesExpected struct {
	Absent bool
	State  StateFile
}

type preferencesScope struct {
	roots          Engine
	source         string
	sourcePath     string
	sourceIdentity string
	repo           Repository
	sourceRef      string
	checkouts      []Checkout
	ns             Namespace
	manifest       StateFile
	pin            StateFile
	ancestors      map[string]string
	directories    map[string]string // Empty identity records explicit absence.
	placement      PreferencesExpected
	presentation   PreferencesExpected
}

// PreferencesObservation is immutable. Bytes and Expected return independent
// copies. The presentation schema and label semantics belong to the UI service.
type PreferencesObservation struct{ scope *preferencesScope }

func (o PreferencesObservation) Bytes() []byte {
	if o.scope == nil {
		return nil
	}
	return append([]byte(nil), o.scope.presentation.State.Data...)
}

func clonePreferencesExpected(e PreferencesExpected) PreferencesExpected {
	e.State.Data = append([]byte(nil), e.State.Data...)
	return e
}

func (o PreferencesObservation) Expected() PreferencesExpected {
	if o.scope == nil {
		return PreferencesExpected{}
	}
	return clonePreferencesExpected(o.scope.presentation)
}

// PreferencesReview is a process-local immutable capability for exactly one
// document and original observation. It is not a JSON lifecycle action.
type PreferencesReview struct {
	scope       *preferencesScope
	kind        stateLeaf
	proposed    string
	rootChoice  string
	touchedRefs []string
	ancestors   map[string]string
}

// MatchesPlacementObservation checks provenance, not equivalent metadata. Only
// the original observation (or a value copy) matches; a fresh read needs review.
func (r PreferencesReview) MatchesPlacementObservation(o PlacementObservation) bool {
	return r.kind == placementPreferencesLeaf && r.scope != nil && o.scope != nil && r.scope == o.scope
}

// MatchesPresentationObservation binds a review to its original UI observation,
// independently of equal absence, expected-state copies, or proposed bytes.
func (r PreferencesReview) MatchesPresentationObservation(o PreferencesObservation) bool {
	return r.kind == presentationPreferencesLeaf && r.scope != nil && o.scope != nil && r.scope == o.scope
}

func (r PreferencesReview) ProposedBytes() []byte { return []byte(r.proposed) }
func (r PreferencesReview) RootChoice() string    { return r.rootChoice }
func (r PreferencesReview) TouchedRefs() []string { return append([]string(nil), r.touchedRefs...) }
func (r PreferencesReview) Expected() PreferencesExpected {
	if r.scope == nil {
		return PreferencesExpected{}
	}
	if r.kind == placementPreferencesLeaf {
		return clonePreferencesExpected(r.scope.placement)
	}
	return clonePreferencesExpected(r.scope.presentation)
}

type PreferencesSaveResult struct {
	Publication Publication
	// True if new namespace metadata is physically evidenced, including partial
	// initialization on failure. It does not promise successful document saving.
	NamespaceInitialized bool
}

func readPreferencesExpected(root string, kind stateLeaf) (PreferencesExpected, error) {
	name, limit, err := leafSpec(kind, "")
	if err != nil {
		return PreferencesExpected{}, err
	}
	f, err := readPrivateFile(filepath.Join(root, name), limit)
	if err == ErrOperationNotFound {
		return PreferencesExpected{Absent: true}, nil
	}
	if err != nil {
		return PreferencesExpected{}, err
	}
	return PreferencesExpected{State: f}, nil
}

func samePreferencesExpected(a, b PreferencesExpected) bool {
	return a.Absent == b.Absent && (a.Absent || sameStateFile(a.State, b.State))
}

func preferencesSourceRef(s Snapshot) string {
	for _, c := range s.Checkouts {
		if c.Path == s.Repository.SourceDir && c.Available && !c.Bare && !c.Prunable {
			return c.CheckoutRef
		}
	}
	return ""
}

func capturePreferences(ctx context.Context, e Engine, source string, owned bool) (*preferencesScope, error) {
	e, s, ancestors, err := ownerScope(ctx, e, source)
	if err != nil || preferencesSourceRef(s) == "" {
		return nil, ErrStateBlocked
	}
	result := &preferencesScope{roots: e, source: source, repo: s.Repository, sourceRef: preferencesSourceRef(s), checkouts: s.Checkouts, ancestors: ancestors, directories: map[string]string{}}
	result.sourcePath, err = CanonicalPath(source)
	if err != nil {
		return nil, ErrStateBlocked
	}
	result.sourceIdentity, err = PathIdentity(result.sourcePath)
	if err != nil {
		return nil, ErrStateBlocked
	}
	sourceAncestors, err := captureAncestors(result.sourcePath)
	if err != nil {
		return nil, ErrStateBlocked
	}
	for path, id := range sourceAncestors {
		if previous, ok := ancestors[path]; ok && previous != id {
			return nil, ErrPlanChanged
		}
		ancestors[path] = id
	}
	if !owned {
		lock, err := observedLock(s.Repository.CommonDir)
		if err != nil {
			return nil, err
		}
		if lock.Identity != "" {
			return nil, ErrOperationBusy
		}
	}
	root := filepath.Join(e.StateRoot, s.Repository.ID)
	for _, dir := range []string{e.StateRoot, root} {
		if _, err := os.Lstat(dir); os.IsNotExist(err) {
			result.directories[dir] = ""
			continue
		}
		id, err := privateDirectory(dir)
		if err != nil {
			return nil, ErrStateBlocked
		}
		result.directories[dir] = id
	}
	result.ns, result.manifest, result.pin, err = loadNamespace(e, s.Repository)
	if err != nil && err != ErrNamespaceAbsent {
		return nil, err
	}
	result.placement, err = readPreferencesExpected(root, placementPreferencesLeaf)
	if err != nil {
		return nil, err
	}
	result.presentation, err = readPreferencesExpected(root, presentationPreferencesLeaf)
	if err != nil || validateAncestors(ancestors) != nil {
		return nil, ErrStateBlocked
	}
	return result, nil
}

func samePreferencesScope(a, b *preferencesScope) bool {
	return a != nil && b != nil && a.roots.StateRoot == b.roots.StateRoot && a.roots.DataRoot == b.roots.DataRoot &&
		a.source == b.source && a.sourcePath == b.sourcePath && a.sourceIdentity == b.sourceIdentity && a.repo == b.repo && a.sourceRef == b.sourceRef && a.ns == b.ns &&
		reflect.DeepEqual(a.directories, b.directories) && reflect.DeepEqual(a.ancestors, b.ancestors) &&
		samePreferencesExpected(a.placement, b.placement) && samePreferencesExpected(a.presentation, b.presentation) &&
		(a.ns.ID == "" || sameStateFile(a.manifest, b.manifest) && sameStateFile(a.pin, b.pin))
}

func (e Engine) observePreferences(ctx context.Context, source string) (*preferencesScope, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	first, err := capturePreferences(ctx, e, source, false)
	if err != nil {
		return nil, err
	}
	next, err := capturePreferences(ctx, e, source, false)
	if err != nil {
		return nil, err
	}
	if ctx.Err() != nil || !samePreferencesScope(first, next) || validateAncestors(first.ancestors) != nil {
		return nil, ErrPlanChanged
	}
	lock, err := observedLock(first.repo.CommonDir)
	if err != nil {
		return nil, err
	}
	if lock.Identity != "" {
		return nil, ErrOperationBusy
	}
	return first, nil
}

// ReadPresentationPreferences reads only the fixed UI document. An absent
// document has Expected().Absent=true and nil Bytes(), not an invented default.
func (e Engine) ReadPresentationPreferences(ctx context.Context, source string) (PreferencesObservation, error) {
	s, err := e.observePreferences(ctx, source)
	if err == nil && !s.presentation.Absent {
		err = validatePresentationDocument(s.presentation.State.Data)
	}
	if err != nil {
		return PreferencesObservation{}, err
	}
	return PreferencesObservation{scope: s}, nil
}

// Only the strict generic object/version boundary is enforced here. The caller
// must decode a closed UI schema, preserve off-page/stale entries, and encode
// edits only for touchedRefs. This service deliberately knows no label fields.
func validatePresentationDocument(data []byte) error {
	var fields map[string]json.RawMessage
	var version int
	if len(data) > MaxUIPreferencesBytes || strictJSON(data, &fields) != nil || fields == nil ||
		json.Unmarshal(fields["version"], &version) != nil || version != 1 {
		return ErrStateBlocked
	}
	return nil
}

func validatePreferencesRefs(s Snapshot, refs []string) error {
	if len(refs) > maxInventoryEntries {
		return ErrPlanChanged
	}
	seen := map[string]bool{}
	for _, ref := range refs {
		if !reconciliationHash(ref) || seen[ref] {
			return ErrPlanChanged
		}
		seen[ref] = true
		found := false
		for _, c := range s.Checkouts {
			if c.CheckoutRef == ref && c.Available && !c.Bare && !c.Prunable {
				found = true
			}
		}
		if !found {
			return ErrPlanChanged
		}
	}
	return nil
}

func (e Engine) ReviewPresentationPreferences(ctx context.Context, observation PreferencesObservation, proposed []byte, touchedRefs []string) (PreferencesReview, error) {
	if observation.scope == nil || validatePresentationDocument(proposed) != nil {
		return PreferencesReview{}, ErrStateBlocked
	}
	if !observation.scope.presentation.Absent && validatePresentationDocument(observation.scope.presentation.State.Data) != nil {
		return PreferencesReview{}, ErrStateBlocked
	}
	if validatePreferencesRefs(Snapshot{Checkouts: observation.scope.checkouts}, touchedRefs) != nil {
		return PreferencesReview{}, ErrPlanChanged
	}
	r := PreferencesReview{scope: observation.scope, kind: presentationPreferencesLeaf, proposed: string(proposed), touchedRefs: append([]string(nil), touchedRefs...)}
	if err := e.checkPreferencesReview(ctx, r, false); err != nil {
		return PreferencesReview{}, err
	}
	return r, nil
}

func (e Engine) checkPreferencesReview(ctx context.Context, r PreferencesReview, owned bool) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if r.scope == nil || (r.kind != placementPreferencesLeaf && r.kind != presentationPreferencesLeaf) || validateAncestors(r.scope.ancestors) != nil || validateAncestors(r.ancestors) != nil {
		return ErrPlanChanged
	}
	now, err := capturePreferences(ctx, e, r.scope.source, owned)
	if err != nil {
		return err
	}
	if !samePreferencesScope(r.scope, now) {
		return ErrPlanChanged
	}
	if err := validatePreferencesRefs(Snapshot{Checkouts: now.checkouts}, r.touchedRefs); err != nil {
		return err
	}
	if r.kind == placementPreferencesLeaf {
		root, err := validatePlacementChoice(now.roots, Snapshot{Repository: now.repo, Checkouts: now.checkouts}, r.rootChoice)
		proposed, decodeErr := decodePlacementPreferences([]byte(r.proposed))
		if err != nil || decodeErr != nil || root != proposed {
			return ErrPlanChanged
		}
	}
	next, err := capturePreferences(ctx, e, r.scope.source, owned)
	if err != nil {
		return err
	}
	if ctx.Err() != nil || !samePreferencesScope(r.scope, next) || validateAncestors(r.scope.ancestors) != nil || validatePreferencesRefs(Snapshot{Checkouts: next.checkouts}, r.touchedRefs) != nil {
		return ErrPlanChanged
	}
	if !owned {
		lock, err := observedLock(r.scope.repo.CommonDir)
		if err != nil {
			return err
		}
		if lock.Identity != "" {
			return ErrOperationBusy
		}
	}
	return nil
}

func preferencesCapacity(s *preferencesScope) error {
	if s.ns.ID == "" {
		// There are no records in an uninitialized root. Initialization metadata
		// is bounded independently and cannot consume a full metadata budget.
		if !s.placement.Absent {
			_, err := decodePlacementPreferences(s.placement.State.Data)
			return err
		}
		return nil
	}
	_, _, records, _, err := readRegistryScope(s.ns)
	if err != nil {
		return err
	}
	active := 0
	for _, record := range records {
		if record.Status != "complete" && !leftoverRecovered(record) {
			active++
		}
	}
	if !reconciliationReservationFits(len(records), active, int64(len(s.manifest.Data)+len(s.pin.Data)+37)) {
		return ErrCapacityExceeded
	}
	return nil
}

// SavePreferences never prepares a ledger, ensures a registry, attaches a
// private store, or mutates Git. Only explicit Save can initialize metadata.
func (e Engine) SavePreferences(ctx context.Context, review PreferencesReview) (PreferencesSaveResult, error) {
	return e.savePreferencesWithHooks(ctx, review, secureIOHooks{})
}

func (e Engine) savePreferencesWithHooks(ctx context.Context, r PreferencesReview, hooks secureIOHooks) (result PreferencesSaveResult, resultErr error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := e.checkPreferencesReview(ctx, r, false); err != nil {
		return result, err
	}
	if err := preferencesCapacity(r.scope); err != nil {
		return result, err
	}
	wasAbsent := r.scope.ns.ID == ""
	var initializing Namespace
	previousInitializing := hooks.initializing
	hooks.initializing = func(ns Namespace) {
		initializing = ns
		if previousInitializing != nil {
			previousInitializing(ns)
		}
	}
	// Account for partial initialization even when acquisition cannot return an
	// Owner. Never report initialization merely because mkdir or locking ran.
	defer func() {
		if !wasAbsent || initializing.ID == "" {
			return
		}
		root := filepath.Join(r.scope.roots.StateRoot, r.scope.repo.ID)
		for _, path := range []string{filepath.Join(root, "namespace.json"), filepath.Join(r.scope.repo.CommonDir, ownerPinName)} {
			f, err := readPrivateFile(path, MaxReceiptBytes)
			var ns Namespace
			if err == nil && strictJSON(f.Data, &ns) == nil && ns == initializing {
				result.NamespaceInitialized = true
			}
		}
	}()
	o, err := acquireOwnerGuarded(ctx, e, r.scope.source, true, hooks, func(roots Engine, fresh Snapshot, ns Namespace) error {
		if err := e.checkPreferencesReview(ctx, r, true); err != nil {
			return err
		}
		return preferencesCapacity(r.scope)
	})
	if err != nil {
		return result, err
	}
	fence := func() error {
		// Initialization is the only allowed transition. Keep the original file
		// expectations and physical ancestors; never accept a newly read baseline.
		if ctx.Err() != nil || validateAncestors(r.scope.ancestors) != nil || validateAncestors(r.ancestors) != nil {
			return ErrPlanChanged
		}
		fresh, err := Discover(ctx, r.scope.source)
		if err != nil || fresh.Repository != r.scope.repo || preferencesSourceRef(fresh) != r.scope.sourceRef || validatePreferencesRefs(fresh, r.touchedRefs) != nil {
			return ErrPlanChanged
		}
		sourcePath, err := CanonicalPath(r.scope.source)
		if err != nil || sourcePath != r.scope.sourcePath {
			return ErrPlanChanged
		}
		identity, err := PathIdentity(sourcePath)
		if err != nil || identity != r.scope.sourceIdentity {
			return ErrPlanChanged
		}
		if r.kind == placementPreferencesLeaf {
			root, err := validatePlacementChoice(o.roots, fresh, r.rootChoice)
			proposed, decodeErr := decodePlacementPreferences([]byte(r.proposed))
			if err != nil || decodeErr != nil || root != proposed {
				return ErrPlanChanged
			}
		}
		for _, item := range []struct {
			kind     stateLeaf
			expected PreferencesExpected
		}{{placementPreferencesLeaf, r.scope.placement}, {presentationPreferencesLeaf, r.scope.presentation}} {
			current, err := readPreferencesExpected(o.ns.Root, item.kind)
			if err != nil || !samePreferencesExpected(current, item.expected) {
				return ErrPlanChanged
			}
		}
		if !wasAbsent && o.ns != r.scope.ns {
			return ErrPlanChanged
		}
		if ctx.Err() != nil || validateAncestors(r.scope.ancestors) != nil || validateAncestors(r.ancestors) != nil {
			return ErrPlanChanged
		}
		return nil
	}
	err = o.withOwner(func() error {
		if err := fence(); err != nil {
			return err
		}
		if err := preferencesCapacity(&preferencesScope{ns: o.ns, manifest: o.manifest, pin: o.pin}); err != nil {
			return err
		}
		expected := r.Expected()
		var previous *StateFile
		if !expected.Absent {
			previous = &expected.State
		}
		result.Publication, err = o.writeStateLeaf(r.kind, "", []byte(r.proposed), previous, fence)
		return err
	})
	closeErr := o.Close()
	if err != nil {
		return result, err
	}
	if closeErr != nil {
		return result, closeErr
	}
	return result, nil
}
