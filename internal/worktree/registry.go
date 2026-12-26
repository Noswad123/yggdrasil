package worktree

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"path/filepath"
	"strings"
)

// CheckoutRegistration records creation facts, not current branch or permission.
// Retirement is monotonic; neither a path nor a Git registration can rebind a UUID.
type CheckoutRegistration struct {
	ID                      string `json:"checkout_id"`
	OperationID             string `json:"creation_operation_id,omitempty"`
	RegistrationOperationID string `json:"registration_operation_id,omitempty"`
	OriginKind              string `json:"origin_kind,omitempty"`
	Path                    string `json:"path"`
	CheckoutRef             string `json:"checkout_ref"`
	Branch                  string `json:"branch"`
	Head                    string `json:"head"`
	Retired                 bool   `json:"retired"`
}

func checkoutOriginOperationID(entry CheckoutRegistration) string {
	if entry.OriginKind == registerExistingAction && entry.OperationID == "" {
		return entry.RegistrationOperationID
	}
	return entry.OperationID
}

type RegistryState struct {
	Version     int                    `json:"version"`
	NamespaceID string                 `json:"namespace_id"`
	RepoID      string                 `json:"repo_id"`
	ID          string                 `json:"registry_id"`
	Revision    uint64                 `json:"revision"`
	Entries     []CheckoutRegistration `json:"entries"`
}

type registryLimits struct {
	entries int
	bytes   int64
}

type Registry struct {
	owner  *Owner
	limits registryLimits
}

func NewRegistry(o *Owner) *Registry {
	return &Registry{o, registryLimits{MaxRegistryEntries, MaxRegistryBytes}}
}

// decodeRegistry is deliberately pure: operations enumeration must not recurse
// through receipt back-reference validation.
func decodeRegistry(ns Namespace, file StateFile) (RegistryState, error) {
	return decodeRegistryContext(context.Background(), ns, file)
}

func decodeRegistryContext(ctx context.Context, ns Namespace, file StateFile) (RegistryState, error) {
	if err := ctx.Err(); err != nil {
		return RegistryState{}, err
	}
	var s RegistryState
	if len(file.Data) > MaxRegistryBytes || strictJSON(file.Data, &s) != nil || (s.Version != 1 && s.Version != 2) || s.NamespaceID != ns.ID || s.RepoID != ns.RepoID || !uuidPattern.MatchString(s.ID) || s.Revision == 0 || s.Entries == nil || len(s.Entries) > MaxRegistryEntries {
		return RegistryState{}, ErrStateBlocked
	}
	var fields struct {
		Entries []map[string]json.RawMessage `json:"entries"`
	}
	if json.Unmarshal(file.Data, &fields) != nil {
		return RegistryState{}, ErrStateBlocked
	}
	for i, entry := range fields.Entries {
		if err := ctx.Err(); err != nil {
			return RegistryState{}, err
		}
		adopted := s.Entries[i].OriginKind == registerExistingAction
		if adopted && (s.Version != 2 || len(entry) != 8 || entry["creation_operation_id"] != nil || entry["registration_operation_id"] == nil) || !adopted && (len(entry) != 7 || entry["creation_operation_id"] == nil || entry["registration_operation_id"] != nil || entry["origin_kind"] != nil) {
			return RegistryState{}, ErrStateBlocked
		}
	}
	ids, ops, refs, paths := map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, entry := range s.Entries {
		if err := ctx.Err(); err != nil {
			return RegistryState{}, err
		}
		origin := checkoutOriginOperationID(entry)
		if !uuidPattern.MatchString(entry.ID) || !uuidPattern.MatchString(origin) || !validPathInput(entry.Path) || filepath.Clean(entry.Path) != entry.Path || !validToken(entry.CheckoutRef, 256) || (entry.Branch == "" && entry.OriginKind != registerExistingAction || entry.Branch != "" && !branchSyntax(entry.Branch)) || len(entry.Branch) > MaxPathBytes || !validOID(entry.Head) || ids[entry.ID] || ops[origin] || refs[entry.CheckoutRef] || (!entry.Retired && paths[entry.Path]) {
			return RegistryState{}, ErrStateBlocked
		}
		ids[entry.ID], ops[origin], refs[entry.CheckoutRef] = true, true, true
		if !entry.Retired {
			paths[entry.Path] = true
		}
	}
	return s, nil
}

// readRegistryScope bounds and validates all retained evidence, including legacy
// receipts. stamp includes physical identities as well as bytes for read fences.
func readRegistryScope(ns Namespace) (RegistryState, StateFile, []Receipt, string, error) {
	return readRegistryScopeContext(context.Background(), ns)
}

func readRegistryScopeContext(ctx context.Context, ns Namespace) (RegistryState, StateFile, []Receipt, string, error) {
	return readRegistryScopeUsing(ctx, ns, readNamespaceReceipt)
}

// A per-call reader permits deterministic cancellation tests; it is never
// retained by the namespace or shared with another observation.
func readRegistryScopeUsing(ctx context.Context, ns Namespace, read func(Namespace, string) (StateFile, error)) (RegistryState, StateFile, []Receipt, string, error) {
	s := RegistryState{Version: 1, NamespaceID: ns.ID, RepoID: ns.RepoID, Entries: []CheckoutRegistration{}}
	if err := ctx.Err(); err != nil {
		return s, StateFile{}, nil, "", err
	}
	file, err := readNamespaceRegistry(ns)
	if err := ctx.Err(); err != nil {
		return s, file, nil, "", err
	}
	if err != nil && err != ErrOperationNotFound {
		return s, file, nil, "", err
	}
	if err == nil {
		s, err = decodeRegistryContext(ctx, ns, file)
		if err != nil {
			return s, file, nil, "", err
		}
	}
	if err := ctx.Err(); err != nil {
		return s, file, nil, "", err
	}
	files, err := namespaceReceiptFilesContext(ctx, ns)
	if err != nil {
		return s, file, nil, "", err
	}
	h := sha256.New()
	h.Write([]byte(file.Identity))
	h.Write(file.Data)
	records := make([]Receipt, 0, len(files))
	byOperation := make(map[string]Receipt, len(files))
	proposals := map[string]string{}
	for _, info := range files {
		if err := ctx.Err(); err != nil {
			return s, file, nil, "", err
		}
		id := strings.TrimSuffix(info.Name, ".json")
		f, err := read(ns, id)
		if err := ctx.Err(); err != nil {
			return s, file, nil, "", err
		}
		if err != nil {
			return s, file, nil, "", ErrStateBlocked
		}
		record, err := decodeReceipt(ns, id, f)
		if err := ctx.Err(); err != nil {
			return s, file, nil, "", err
		}
		if err != nil || ((record.RegistryID != "" || record.CheckoutID != "") && (s.ID == "" || record.RegistryID != s.ID)) {
			return s, file, nil, "", ErrStateBlocked
		}
		if record.ProposedCheckoutID != "" {
			if other, ok := proposals[record.ProposedCheckoutID]; ok && other != id {
				return s, file, nil, "", ErrStateBlocked
			}
			proposals[record.ProposedCheckoutID] = id
		}
		h.Write([]byte(id + "\x00" + f.Identity + "\x00"))
		h.Write(f.Data)
		records = append(records, record)
		byOperation[id] = record
	}
	byID := make(map[string]CheckoutRegistration, len(s.Entries))
	for _, entry := range s.Entries {
		if err := ctx.Err(); err != nil {
			return s, file, nil, "", err
		}
		record, ok := byOperation[checkoutOriginOperationID(entry)]
		originValid := record.Intent.Action == "create" && entry.OriginKind == "" && (record.Phases.Git.State == "unknown" || record.Phases.Git.State == "succeeded")
		if entry.OriginKind == registerExistingAction {
			originValid = record.Intent.Action == registerExistingAction && registrationEntryMatches(record, entry)
		}
		if !ok || !originValid || record.RegistryID != s.ID || record.ProposedCheckoutID != entry.ID || record.Plan.Path != entry.Path || record.Plan.Branch != entry.Branch || record.Plan.BaseCommit != entry.Head || (record.CheckoutID != "" && (record.CheckoutID != entry.ID || record.CheckoutRef != entry.CheckoutRef)) {
			return s, file, nil, "", ErrStateBlocked
		}
		byID[entry.ID] = entry
	}
	for _, record := range records {
		if err := ctx.Err(); err != nil {
			return s, file, nil, "", err
		}
		if record.CheckoutID != "" {
			entry, ok := byID[record.CheckoutID]
			if !ok || checkoutOriginOperationID(entry) != record.OperationID || entry.CheckoutRef != record.CheckoutRef {
				return s, file, nil, "", ErrStateBlocked
			}
		}
	}
	for _, validate := range []func() error{
		func() error { return validateAttachmentRetryRelationsContext(ctx, s, records) },
		func() error { return validateRemovalRelationsContext(ctx, s, records) },
		func() error { return validateHostedOpenRelationsContext(ctx, s, records) },
		func() error { return validateRegistrationPresentationRelationsContext(ctx, records) },
	} {
		if err := ctx.Err(); err != nil {
			return s, file, nil, "", err
		}
		err := validate()
		if canceled := ctx.Err(); canceled != nil {
			return s, file, nil, "", canceled
		}
		if err != nil {
			return s, file, nil, "", err
		}
	}
	return s, file, records, hex.EncodeToString(h.Sum(nil)), nil
}

func (r *Registry) reserve(s RegistryState, records []Receipt, proposedID string) error {
	if r.limits.entries < 1 || r.limits.entries > MaxRegistryEntries || r.limits.bytes < 1 || r.limits.bytes > MaxRegistryBytes {
		return ErrStateBlocked
	}
	ids := make(map[string]bool, len(s.Entries)+len(records)+1)
	for _, entry := range s.Entries {
		ids[entry.ID] = true
	}
	pending := map[string]bool{}
	for _, record := range records {
		if record.ProposedCheckoutID != "" {
			abandoned := record.Intent.Action == "create" && preparedAbandoned(record)
			if !ids[record.ProposedCheckoutID] && !(record.Status == "complete" && record.Phases.Git.State == "failed") && !abandoned {
				pending[record.ProposedCheckoutID] = true
			}
			ids[record.ProposedCheckoutID] = true
		}
	}
	newAdmission := s.ID == "" || proposedID != "" && !ids[proposedID]
	if proposedID != "" {
		if !ids[proposedID] {
			pending[proposedID] = true
		}
		ids[proposedID] = true
	}
	encoded, err := marshalState(s)
	if err != nil {
		return err
	}
	overhead := int64(len(r.owner.manifest.Data) + len(r.owner.pin.Data) + len(r.owner.lock.Data) + maxPlacementPreferencesBytes)
	// A retained proposed ID already owns its reservation. Finalization must
	// remain possible for pre-UI namespaces; genuinely new IDs pay both slots.
	reserveUI := newAdmission
	if !newAdmission {
		_, err := readNamespaceLeaf(r.owner.ns, presentationPreferencesLeaf, "")
		if err != nil && err != ErrOperationNotFound {
			return err
		}
		reserveUI = err == nil
	}
	if reserveUI {
		overhead += MaxUIPreferencesBytes
	}
	// Published immutable entries use their actual encoded bytes; only outstanding
	// unknown registrations need a worst-case slot. Tombstones are never evicted.
	if len(s.Entries)+len(pending) > r.limits.entries || int64(len(encoded)+64)+int64(len(pending))*RegistryEntryReservation > r.limits.bytes || int64(len(records))*MaxReceiptBytes+MaxRegistryBytes+overhead > MaxLifecycleMetadata {
		return ErrCapacityExceeded
	}
	return nil
}

func (r *Registry) Ensure() (RegistryState, error) {
	state, _, err := r.ensureObserved()
	return state, err
}

func (r *Registry) ensureObserved() (RegistryState, StateFile, error) {
	var result RegistryState
	var observed StateFile
	if r == nil || r.owner == nil {
		return result, observed, ErrStateBlocked
	}
	err := r.owner.withOwner(func() error {
		s, file, records, _, err := readRegistryScope(r.owner.ns)
		if err != nil {
			return err
		}
		if err := r.reserve(s, records, ""); err != nil {
			return err
		}
		if s.ID == "" {
			s.ID, err = NewOperationID()
			if err != nil {
				return ErrStateBlocked
			}
			s.Revision = 1
			if err := r.save(s, nil); err != nil {
				return err
			}
			file = r.owner.lastPublication
		}
		result = s
		observed = file
		return nil
	})
	if err != nil {
		return RegistryState{}, StateFile{}, err
	}
	return result, observed, nil
}

func (r *Registry) save(s RegistryState, expected *StateFile) error {
	data, err := marshalState(s)
	if err != nil || int64(len(data)+1) > r.limits.bytes {
		return ErrCapacityExceeded
	}
	data = append(data, '\n')
	if _, err := decodeRegistry(r.owner.ns, StateFile{Data: data}); err != nil {
		return err
	}
	publication, err := r.owner.writeRegistryFile(data, expected)
	if err != nil {
		return err
	}
	if publication != PublishedSynced {
		return ErrStateBlocked
	}
	return nil
}

func (r *Registry) CanReserve(proposedID string) error {
	if r == nil || r.owner == nil || !uuidPattern.MatchString(proposedID) {
		return ErrStateBlocked
	}
	return r.owner.withOwner(func() error {
		s, _, records, _, err := readRegistryScope(r.owner.ns)
		if err != nil {
			return err
		}
		if s.ID == "" {
			return ErrStateBlocked
		}
		return r.reserve(s, records, proposedID)
	})
}

func (r *Registry) RegisterCreated(ctx context.Context, proposedID, operationID string, observed Checkout) (CheckoutRegistration, error) {
	entry, _, err := r.registerCreatedObserved(ctx, proposedID, operationID, observed)
	return entry, err
}

func (r *Registry) registerCreatedObserved(ctx context.Context, proposedID, operationID string, observed Checkout) (CheckoutRegistration, StateFile, error) {
	var result CheckoutRegistration
	var published StateFile
	if r == nil || r.owner == nil || !uuidPattern.MatchString(proposedID) || !uuidPattern.MatchString(operationID) {
		return result, published, ErrStateBlocked
	}
	err := r.owner.withOwner(func() error {
		s, file, records, stamp, err := readRegistryScope(r.owner.ns)
		if err != nil {
			return err
		}
		var record Receipt
		for _, candidate := range records {
			if candidate.OperationID == operationID {
				record = candidate
			}
		}
		if s.ID == "" || record.RegistryID != s.ID || record.ProposedCheckoutID != proposedID || record.Intent.Action != "create" || record.Intent.DataRoot != r.owner.roots.DataRoot || record.Intent.StateRoot != r.owner.roots.StateRoot || record.Plan.Path != observed.Path || record.Plan.Branch != observed.Branch || record.Plan.BaseCommit != observed.Head || !observed.Available || observed.Main || observed.Bare || observed.Prunable {
			return ErrOperationConflict
		}
		fresh, err := Discover(ctx, r.owner.repo.SourceDir)
		if err != nil || ctx.Err() != nil || fresh.Repository.ID != r.owner.repo.ID || fresh.Repository.CommonDir != r.owner.repo.CommonDir {
			return ErrStateBlocked
		}
		found := false
		for _, c := range fresh.Checkouts {
			if c.Path == observed.Path && c.CheckoutRef == observed.CheckoutRef && c.Available && !c.Main && !c.Bare && !c.Prunable && c.Branch == observed.Branch && c.Head == observed.Head {
				found = true
			}
		}
		if !found {
			return ErrOperationConflict
		}
		_, currentFile, currentRecords, currentStamp, err := readRegistryScope(r.owner.ns)
		if err != nil {
			return err
		}
		if !sameStateFile(file, currentFile) || currentStamp != stamp {
			return ErrStaleReceipt
		}
		records = currentRecords
		entry := CheckoutRegistration{ID: proposedID, OperationID: operationID, Path: observed.Path, CheckoutRef: observed.CheckoutRef, Branch: observed.Branch, Head: observed.Head}
		for _, old := range s.Entries {
			if old.ID == proposedID || old.OperationID == operationID || old.CheckoutRef == observed.CheckoutRef {
				expected := entry
				expected.Retired = old.Retired
				if old != expected {
					return ErrOperationConflict
				}
				result = old
				published = currentFile
				return nil
			}
		}
		if record.Status != "applying" || record.PendingPhase != "git" || record.Phases.Git.State != "unknown" {
			return ErrOperationConflict
		}
		if err := r.reserve(s, records, proposedID); err != nil {
			return err
		}
		if s.Revision == math.MaxUint64 {
			return ErrCapacityExceeded
		}
		for i := range s.Entries {
			if s.Entries[i].Path == entry.Path {
				s.Entries[i].Retired = true
			}
		}
		s.Entries = append(s.Entries, entry)
		s.Revision++
		if err := r.save(s, &file); err != nil {
			return err
		}
		published = r.owner.lastPublication
		result = entry
		return nil
	})
	if err != nil {
		return CheckoutRegistration{}, StateFile{}, err
	}
	return result, published, nil
}

func (r *Registry) Snapshot() (RegistryState, error) {
	var result RegistryState
	if r == nil || r.owner == nil {
		return result, ErrStateBlocked
	}
	err := r.owner.withOwner(func() error {
		s, _, _, _, err := readRegistryScope(r.owner.ns)
		if err == nil {
			result = s
		}
		return err
	})
	return result, err
}

// ObserveRegistry is a bounded observation, not a globally atomic Git snapshot.
func ObserveRegistry(ctx context.Context, e Engine, source string) (RegistryState, error) {
	for attempt := 0; attempt < 3; attempt++ {
		ns, err := ObserveNamespace(ctx, e, source)
		if err != nil {
			return RegistryState{}, err
		}
		_, _, _, first, firstErr := readRegistryScopeContext(ctx, ns)
		if err := ctx.Err(); err != nil {
			return RegistryState{}, err
		}
		again, err := ObserveNamespace(ctx, e, source)
		if err != nil {
			return RegistryState{}, err
		}
		if again != ns {
			return RegistryState{}, ErrStateBlocked
		}
		s, _, _, second, secondErr := readRegistryScopeContext(ctx, ns)
		if err := ctx.Err(); err != nil {
			return RegistryState{}, err
		}
		final, err := ObserveNamespace(ctx, e, source)
		if err != nil {
			return RegistryState{}, err
		}
		if final != ns || firstErr != nil || secondErr != nil {
			return RegistryState{}, ErrStateBlocked
		}
		if first == second {
			return s, nil
		}
	}
	return RegistryState{}, ErrOperationBusy
}
