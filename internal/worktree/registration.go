package worktree

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"

	"yggdrasil/internal/store"
)

func registrationScope(ctx context.Context, e Engine, source string) (Namespace, RegistryState, []Receipt, string, error) {
	ns, err := ObserveNamespace(ctx, e, source)
	if err == ErrNamespaceAbsent {
		raw, err := Discover(ctx, source)
		if err != nil {
			return Namespace{}, RegistryState{}, nil, "", ErrStateBlocked
		}
		stamp, err := registrationUninitializedScope(e, raw.Repository)
		return Namespace{}, RegistryState{}, nil, stamp, err
	}
	if err != nil {
		return ns, RegistryState{}, nil, "", err
	}
	reg, _, records, stamp, err := readRegistryScope(ns)
	if err != nil {
		return ns, reg, records, "", err
	}
	loaded, manifest, pin, err := loadNamespace(e, Repository{ID: ns.RepoID, CommonDir: ns.CommonDir})
	if err != nil || loaded != ns {
		return ns, reg, records, "", ErrStaleReceipt
	}
	return ns, reg, records, registrationMetadataDigest(ns, manifest, pin, stamp), nil
}

func registrationUninitializedScope(e Engine, repo Repository) (string, error) {
	if _, _, _, err := loadNamespace(e, repo); err != ErrNamespaceAbsent {
		return "", ErrPlanChanged
	}
	root := filepath.Join(e.StateRoot, repo.ID)
	ancestors, err := registrationAncestors(root)
	if err != nil {
		return "", err
	}
	data, err := marshalState(ancestors)
	if err != nil {
		return "", err
	}
	var preferences StateFile
	if _, err := os.Lstat(filepath.Join(root, "preferences.json")); err == nil {
		preferences, err = readPrivateFile(filepath.Join(root, "preferences.json"), maxPlacementPreferencesBytes)
		if err != nil {
			return "", err
		}
	} else if !os.IsNotExist(err) {
		return "", ErrStateBlocked
	}
	return digest("ygg.registration.uninitialized.v1", string(data), preferences.Identity, string(preferences.Data)), nil
}

func registrationMetadataDigest(ns Namespace, manifest, pin StateFile, stamp string) string {
	data, err := marshalState(ns)
	if err != nil {
		return ""
	}
	return digest("ygg.registration.scope.v1", string(data), manifest.Identity, string(manifest.Data), pin.Identity, string(pin.Data), stamp)
}

func (e Engine) captureExistingRegistration(ctx context.Context, source, id string, p OpenParams, proposed string) (existingRegistrationReview, error) {
	var zero existingRegistrationReview
	params := existingRegistrationParams{1, p, proposed}
	data, err := marshalState(params)
	if err != nil {
		return zero, err
	}
	intent, hash, err := canonicalIntent(OriginalIntent{Action: registerExistingAction, SourceDir: source, DataRoot: e.DataRoot, StateRoot: e.StateRoot, Params: data})
	if err != nil || !uuidPattern.MatchString(id) {
		return zero, ErrOperationConflict
	}
	ns, reg, records, stamp, err := registrationScope(ctx, e, source)
	if err != nil {
		return zero, err
	}
	raw, err := Discover(ctx, source)
	if err != nil || raw.Repository.SourceDir != source {
		return zero, ErrStateBlocked
	}
	selected, code := selectCheckout(raw, "", p.Path, p.Branch)
	if code != "" || p.Path != "" && p.Path != selected.Path || selected.Bare || selected.Prunable || !selected.Available || !validOID(selected.Head) {
		return zero, ErrOperationConflict
	}
	for _, entry := range reg.Entries {
		if entry.ID == proposed || entry.CheckoutRef == selected.CheckoutRef || !entry.Retired && overlapsPath(entry.Path, selected.Path) {
			return zero, ErrOperationConflict
		}
	}
	for _, record := range records {
		if record.OperationID == id || record.ProposedCheckoutID == proposed {
			return zero, ErrOperationConflict
		}
		if !leftoverRecovered(record) && (record.PendingPhase == "git" || record.Status != "complete" && (overlapsPath(record.Plan.Path, selected.Path) || selected.Branch != "" && selected.Branch == record.Plan.Branch)) {
			return zero, ErrOperationBusy
		}
	}
	absence, err := store.ObserveUnconfigured(ctx, selected.Path, e.DataRoot)
	if err != nil {
		return zero, err
	}
	root, err := PathIdentity(selected.Path)
	if err != nil {
		return zero, ErrStateBlocked
	}
	target, err := Discover(ctx, selected.Path)
	if err != nil || target.Repository.ID != raw.Repository.ID || target.Repository.CommonDir != raw.Repository.CommonDir || target.Repository.SourceDir != selected.Path {
		return zero, ErrPlanChanged
	}
	admin, err := PathIdentity(target.Repository.GitDir)
	if err != nil || selected.Main != (target.Repository.GitDir == raw.Repository.CommonDir) {
		return zero, ErrPlanChanged
	}
	role := "linked"
	if selected.Main {
		role = "main"
	}
	parent := filepath.Dir(selected.Path)
	parentIdentity, err := PathIdentity(parent)
	if err != nil {
		return zero, ErrStateBlocked
	}
	next, err := Discover(ctx, source)
	if err != nil || !reflect.DeepEqual(raw, next) {
		return zero, ErrPlanChanged
	}
	lastNS, _, _, lastStamp, err := registrationScope(ctx, e, source)
	if err != nil || lastNS != ns || lastStamp != stamp || ctx.Err() != nil {
		return zero, ErrStaleReceipt
	}
	plan := Plan{Version: Version, Action: registerExistingAction, OperationID: id, OriginalIntentDigest: hash, RepoID: raw.Repository.ID, SourceDir: source, InventoryRevision: raw.Revision, Path: selected.Path, CheckoutRef: selected.CheckoutRef, Branch: selected.Branch, BaseCommit: selected.Head, ParentPath: parent, ParentIdentity: parentIdentity, Warnings: []string{"Register existing checkout metadata only; Git and attachment are not attempted", "Existing initialized private stores cannot be adopted", "Presentation is a separate operation after registration and lease release"}}
	plan.Digest, err = planDigest(plan)
	if err != nil {
		return zero, err
	}
	return existingRegistrationReview{intent, plan, existingRegistrationEvidence{Version: 1, RootIdentity: root, AdminIdentity: admin, AdminRole: role, Main: selected.Main, Detached: selected.Detached, Unconfigured: absence}, ns.ID, stamp}, nil
}

func (e Engine) reviewExistingRegistration(ctx context.Context, req Request, p OpenParams) (existingRegistrationReview, error) {
	proposed, err := NewOperationID()
	if err != nil {
		return existingRegistrationReview{}, err
	}
	return e.captureExistingRegistration(ctx, req.SourceDir, req.OperationID, p, proposed)
}

// Include missing nodes as well as physical identities. Only initialize's own
// StateRoot ancestor creation may change these facts after fenced admission.
func registrationAncestors(paths ...string) (map[string]string, error) {
	result := map[string]string{}
	for _, path := range paths {
		for p := path; ; p = filepath.Dir(p) {
			if _, ok := result[p]; ok {
				break
			}
			st, err := os.Lstat(p)
			if os.IsNotExist(err) {
				result[p] = "absent"
			} else if err != nil || !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
				return nil, ErrStateBlocked
			} else {
				identity, err := secureIdentity(st)
				if err != nil {
					return nil, ErrStateBlocked
				}
				result[p] = identity
			}
			if filepath.Dir(p) == p {
				break
			}
		}
	}
	return result, nil
}

func qualifyRegistrationTarget(ctx context.Context, fresh Snapshot, review existingRegistrationReview) error {
	if fresh.Repository.SourceDir != review.Plan.SourceDir || fresh.Repository.ID != review.Plan.RepoID || fresh.Revision != review.Plan.InventoryRevision {
		return ErrPlanChanged
	}
	found := false
	for _, c := range fresh.Checkouts {
		if c.Path == review.Plan.Path && c.CheckoutRef == review.Plan.CheckoutRef && c.Branch == review.Plan.Branch && c.Head == review.Plan.BaseCommit && c.Main == review.Evidence.Main && c.Detached == review.Evidence.Detached && c.Available && !c.Bare && !c.Prunable {
			found = true
		}
	}
	root, rootErr := PathIdentity(review.Plan.Path)
	target, targetErr := Discover(ctx, review.Plan.Path)
	admin, adminErr := PathIdentity(target.Repository.GitDir)
	parent, parentErr := PathIdentity(review.Plan.ParentPath)
	if !found || rootErr != nil || root != review.Evidence.RootIdentity || targetErr != nil || target.Repository.SourceDir != review.Plan.Path || target.Repository.ID != fresh.Repository.ID || target.Repository.CommonDir != fresh.Repository.CommonDir || adminErr != nil || admin != review.Evidence.AdminIdentity || review.Evidence.Main != (target.Repository.GitDir == fresh.Repository.CommonDir) || parentErr != nil || parent != review.Plan.ParentIdentity || review.Plan.ParentPath != filepath.Dir(review.Plan.Path) {
		return ErrPlanChanged
	}
	last, err := Discover(ctx, fresh.Repository.SourceDir)
	if err != nil || last.Repository != fresh.Repository || last.Revision != fresh.Revision || ctx.Err() != nil {
		return ErrPlanChanged
	}
	return nil
}

// Reserve registration metadata only. The hosted child is admitted separately
// after release and may truthfully report a post-registration capacity failure.
func registrationAdmissionCapacity(review existingRegistrationReview, ns Namespace, reg RegistryState, records []Receipt, controlBytes int) error {
	if reg.Revision == math.MaxUint64 {
		return ErrCapacityExceeded
	}
	const placeholderID = "ffffffff-ffff-4fff-bfff-ffffffffffff"
	if ns.ID == "" {
		ns.ID = placeholderID
		// Initialization's two bounded namespace files do not exist yet.
		controlBytes = 2*MaxReceiptBytes + 37
	}
	active := 0
	ids := map[string]bool{}
	for _, entry := range reg.Entries {
		ids[entry.ID] = true
	}
	pending := map[string]bool{}
	for _, record := range records {
		if record.Status != "complete" && !leftoverRecovered(record) {
			active++
		}
		if record.ProposedCheckoutID != "" && !ids[record.ProposedCheckoutID] && !(record.Status == "complete" && record.Phases.Git.State == "failed") && !(record.Intent.Action == "create" && preparedAbandoned(record)) {
			pending[record.ProposedCheckoutID] = true
		}
	}
	pendingID, err := decodeExistingRegistrationParams(review.Intent)
	if err != nil {
		return err
	}
	pending[pendingID.ProposedCheckoutID] = true
	if reg.ID == "" {
		reg.ID, reg.NamespaceID, reg.Revision = placeholderID, ns.ID, 1
	}
	data, err := marshalState(reg)
	if err != nil {
		return err
	}
	if !reconciliationReservationFits(len(records)+1, active+1, int64(controlBytes)) || len(reg.Entries)+len(pending) > MaxRegistryEntries || int64(len(data)+64)+int64(len(pending))*RegistryEntryReservation > MaxRegistryBytes {
		return ErrCapacityExceeded
	}
	evidence := review.Evidence
	r := Receipt{Version: 1, NamespaceID: ns.ID, RepoID: review.Plan.RepoID, OperationID: review.Plan.OperationID, Intent: review.Intent, IntentDigest: review.Plan.OriginalIntentDigest, Plan: review.Plan, Revision: 1, Status: "prepared", OwnerEpoch: placeholderID, Phases: emptyPhases(), RegistryID: reg.ID, ProposedCheckoutID: pendingID.ProposedCheckoutID, ExistingRegistration: &evidence}
	if !receiptAdmissionFits(r) {
		return ErrCapacityExceeded
	}
	return nil
}

// Registration has no worker/effect phase. Its prepared receipt reserves only
// metadata. A publication crash remains prepared and is never resumed by replay.
func (e Engine) applyExistingRegistration(ctx context.Context, review existingRegistrationReview) (result hostedOpenResult, resultErr error) {
	return e.applyExistingRegistrationWithHooks(ctx, review, existingRegistrationHooks{})
}

type existingRegistrationHooks struct {
	beforeAcquire func()
	afterAcquire  func(*Owner)
	afterPrepared func(*Owner) error
	afterRegistry func(*Owner) error
}

func (e Engine) applyExistingRegistrationWithHooks(ctx context.Context, review existingRegistrationReview, hooks existingRegistrationHooks) (result hostedOpenResult, resultErr error) {
	p, err := decodeExistingRegistrationParams(review.Intent)
	if err != nil {
		return result, err
	}
	canonical, hash, err := canonicalIntent(review.Intent)
	if err != nil || hash != review.Plan.OriginalIntentDigest || !e.publicIntentRoots(Request{SourceDir: review.Plan.SourceDir}, canonical) {
		return result, ErrOperationConflict
	}
	if retained, lookupErr := InspectOperation(ctx, e, review.Intent.SourceDir, review.Plan.OperationID); lookupErr == nil {
		if retained.IntentDigest != hash || retained.Intent.Action != registerExistingAction {
			return result, ErrOperationConflict
		}
		return hostedOpenResult{Receipt: &retained, Historical: true}, nil
	} else if lookupErr != ErrOperationNotFound {
		return result, lookupErr
	}
	if err := e.preflightCreatePresentation(ctx, p.OriginalOpen.Presentation); err != nil {
		return result, err
	}
	current, err := e.captureExistingRegistration(ctx, review.Intent.SourceDir, review.Plan.OperationID, p.OriginalOpen, p.ProposedCheckoutID)
	if err != nil {
		return result, err
	}
	if !reflect.DeepEqual(current, review) {
		return result, ErrPlanChanged
	}
	ancestors, err := registrationAncestors(e.StateRoot, e.DataRoot)
	if err != nil {
		return result, err
	}
	if store.ValidateUnconfiguredAncestors(review.Evidence.Unconfigured, e.DataRoot, ancestors) != nil {
		return result, ErrPlanChanged
	}
	if hooks.beforeAcquire != nil {
		hooks.beforeAcquire()
	}
	o, err := acquireOwnerGuarded(ctx, e, review.Intent.SourceDir, true, secureIOHooks{}, func(roots Engine, fresh Snapshot, ns Namespace) error {
		before, err := registrationAncestors(roots.StateRoot, roots.DataRoot)
		if err != nil || !reflect.DeepEqual(before, ancestors) {
			return ErrPlanChanged
		}
		loaded, manifest, pin, loadErr := loadNamespace(roots, fresh.Repository)
		reg := RegistryState{Version: 1, RepoID: fresh.Repository.ID, Entries: []CheckoutRegistration{}}
		var records []Receipt
		if review.NamespaceID == "" {
			if ns.ID != "" || loadErr != ErrNamespaceAbsent {
				return ErrPlanChanged
			}
			stamp, err := registrationUninitializedScope(roots, fresh.Repository)
			if err != nil || stamp != review.ScopeDigest {
				return ErrPlanChanged
			}
		} else {
			if loadErr != nil || loaded != ns || ns.ID != review.NamespaceID {
				return ErrPlanChanged
			}
			var stamp string
			reg, _, records, stamp, err = readRegistryScope(ns)
			if err != nil {
				return err
			}
			if registrationMetadataDigest(ns, manifest, pin, stamp) != review.ScopeDigest {
				return ErrPlanChanged
			}
		}
		absence, err := store.ObserveUnconfigured(ctx, review.Plan.Path, roots.DataRoot)
		if err != nil || absence != review.Evidence.Unconfigured {
			return ErrPlanChanged
		}
		if err := qualifyRegistrationTarget(ctx, fresh, review); err != nil {
			return err
		}
		after, err := registrationAncestors(roots.StateRoot, roots.DataRoot)
		if err != nil || !reflect.DeepEqual(before, after) {
			return ErrPlanChanged
		}
		return registrationAdmissionCapacity(review, ns, reg, records, len(manifest.Data)+len(pin.Data)+37)
	})
	if err != nil {
		return result, err
	}
	defer func() {
		if o.Close() != nil {
			resultErr = ErrStateBlocked
		}
	}()
	if hooks.afterAcquire != nil {
		hooks.afterAcquire(o)
	}
	err = o.withOwner(func() error {
		if retained, _, lookupErr := NewLedger(o).load(review.Plan.OperationID); lookupErr == nil {
			if retained.IntentDigest != hash || retained.Intent.Action != registerExistingAction {
				return ErrOperationConflict
			}
			result.Receipt, result.Historical = &retained, true
			return nil
		} else if lookupErr != ErrOperationNotFound {
			return lookupErr
		}
		reg, file, records, stamp, err := readRegistryScope(o.ns)
		if err != nil {
			return err
		}
		if review.NamespaceID == "" {
			if reg.ID != "" || len(records) != 0 {
				return ErrPlanChanged
			}
		} else if o.ns.ID != review.NamespaceID || registrationMetadataDigest(o.ns, o.manifest, o.pin, stamp) != review.ScopeDigest {
			return ErrPlanChanged
		}
		// Initialization may create shared missing ancestors, but only the exact
		// StateRoot creation path captured by this owner may change absence facts.
		fresh, err := Discover(ctx, o.repo.SourceDir)
		if err != nil {
			return ErrPlanChanged
		}
		before, err := registrationAncestors(e.StateRoot, e.DataRoot)
		if err != nil {
			return err
		}
		for path, identity := range ancestors {
			if before[path] == identity {
				continue
			}
			onStatePath := path == e.StateRoot || strings.HasPrefix(e.StateRoot, path+string(os.PathSeparator))
			if review.NamespaceID != "" || identity != "absent" || before[path] == "absent" || !onStatePath || o.ancestors[path] != before[path] {
				return ErrPlanChanged
			}
		}
		absence, absenceErr := store.ObserveUnconfigured(ctx, review.Plan.Path, e.DataRoot)
		after, ancestorErr := registrationAncestors(e.StateRoot, e.DataRoot)
		// Both opaque digests must match the exact physical maps above. Only then
		// may the independently qualified owned creation update the stored digest.
		reviewedScope := review.Evidence.Unconfigured
		if store.ValidateUnconfiguredAncestors(reviewedScope, e.DataRoot, ancestors) != nil || store.ValidateUnconfiguredAncestors(absence, e.DataRoot, before) != nil {
			return ErrPlanChanged
		}
		reviewedScope.AncestorDigest = absence.AncestorDigest
		if absenceErr != nil || ancestorErr != nil || !reflect.DeepEqual(before, after) || absence != reviewedScope {
			return ErrPlanChanged
		}
		if err := qualifyRegistrationTarget(ctx, fresh, review); err != nil {
			return err
		}
		ledger, registry := NewLedger(o), NewRegistry(o)
		if reg.Revision == math.MaxUint64 {
			return ErrCapacityExceeded
		}
		if err := ledger.capacity(records); err != nil {
			return err
		}
		if err := registry.reserve(reg, records, p.ProposedCheckoutID); err != nil {
			return err
		}
		initializeRegistry := reg.ID == ""
		if initializeRegistry {
			reg.ID, err = NewOperationID()
			if err != nil {
				return err
			}
			reg.Revision = 1
		}
		evidence := review.Evidence
		evidence.Unconfigured = absence
		r := Receipt{Version: 1, NamespaceID: o.ns.ID, RepoID: o.ns.RepoID, OperationID: review.Plan.OperationID, Intent: review.Intent, IntentDigest: review.Plan.OriginalIntentDigest, Plan: review.Plan, Revision: 1, Status: "prepared", OwnerEpoch: o.epoch, Phases: emptyPhases(), RegistryID: reg.ID, ProposedCheckoutID: p.ProposedCheckoutID, ExistingRegistration: &evidence}
		if !receiptAdmissionFits(r) {
			return ErrCapacityExceeded
		}
		if initializeRegistry {
			if err := registry.save(reg, nil); err != nil {
				return err
			}
			file = o.lastPublication
		}
		if err := ledger.save(r, nil); err != nil {
			return err
		}
		preparedFile := o.lastPublication
		prepared := r
		result.Receipt = &prepared
		if hooks.afterPrepared != nil {
			if err := hooks.afterPrepared(o); err != nil {
				return err
			}
		}
		entry := CheckoutRegistration{ID: p.ProposedCheckoutID, RegistrationOperationID: r.OperationID, OriginKind: registerExistingAction, Path: r.Plan.Path, CheckoutRef: r.Plan.CheckoutRef, Branch: r.Plan.Branch, Head: r.Plan.BaseCommit}
		reg.Version = 2
		reg.Entries = append(reg.Entries, entry)
		reg.Revision++
		if err := registry.save(reg, &file); err != nil {
			return err
		}
		// ACK only the exact prepared publication and published registry entry.
		published := o.lastPublication
		if hooks.afterRegistry != nil {
			if err := hooks.afterRegistry(o); err != nil {
				return err
			}
		}
		loaded, err := readNamespaceRegistry(o.ns)
		if err != nil || !sameStateFile(loaded, published) {
			return ErrStateBlocked
		}
		r.CheckoutID, r.CheckoutRef, r.Status, r.Revision = entry.ID, entry.CheckoutRef, "complete", 2
		if err := ledger.save(r, &preparedFile); err != nil {
			return err
		}
		confirmed, err := o.readReceiptFile(r.OperationID)
		if err != nil || !sameStateFile(confirmed, o.lastPublication) {
			return ErrStateBlocked
		}
		result.Receipt = &r
		return nil
	})
	return result, err
}
