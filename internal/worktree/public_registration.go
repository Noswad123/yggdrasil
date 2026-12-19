package worktree

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"reflect"

	"yggdrasil/internal/store"
)

func registrationStateError(req Request, err error) Response {
	if err == store.ErrAttachmentBlocked {
		return failure(req, "registration_store_blocked", "Existing checkout registration requires positive private-store absence; initialized, partial or unsafe stores cannot be adopted")
	}
	return createStateError(req, err)
}

func registrationPresentationID(parent string) string {
	b := sha256.Sum256([]byte("ygg.worktree.registration.presentation.v1\x00" + parent))
	b[6], b[8] = b[6]&0x0f|0x80, b[8]&0x3f|0x80
	s := hex.EncodeToString(b[:16])
	return s[:8] + "-" + s[8:12] + "-" + s[12:16] + "-" + s[16:20] + "-" + s[20:]
}

func qualifyRegistrationPresentation(id string, p hostedOpenParams, parent Receipt, records []Receipt) error {
	if p.RegistrationOrigin == "" {
		if parent.Intent.Action == registerExistingAction && id == registrationPresentationID(parent.OperationID) {
			return ErrOperationConflict
		}
		return nil
	}
	choices, err := decodeExistingRegistrationParams(parent.Intent)
	if err != nil || !existingRegistrationReady(parent) || p.RegistrationOrigin != parent.OperationID || p.Mode != "create" || p.Public != nil || p.Destination != (hostDestination{choices.OriginalOpen.Presentation.AdapterID, choices.OriginalOpen.Presentation.EndpointID, choices.OriginalOpen.Presentation.HostInstance}) {
		return ErrOperationConflict
	}
	if p.RetryOfOperationID == "" {
		if id != registrationPresentationID(parent.OperationID) {
			return ErrOperationConflict
		}
	} else {
		found := false
		for _, r := range records {
			if r.OperationID == p.RetryOfOperationID {
				previous, err := decodeHostedOpenParams(r.Intent)
				if err == nil && previous.RegistrationOrigin == p.RegistrationOrigin {
					found = true
				}
			}
		}
		if !found {
			return ErrOperationConflict
		}
	}
	return nil
}

func validateRegistrationPresentationRelations(records []Receipt) error {
	byID := map[string]Receipt{}
	successors := map[string]bool{}
	for _, r := range records {
		byID[r.OperationID] = r
	}
	for _, r := range records {
		if r.Intent.Action == registerExistingAction {
			if child, ok := byID[registrationPresentationID(r.OperationID)]; ok {
				p, err := decodeHostedOpenParams(child.Intent)
				if err != nil || p.RegistrationOrigin != r.OperationID {
					return ErrStateBlocked
				}
			}
		}
		if r.Intent.Action != hostedOpenAction {
			continue
		}
		p, err := decodeHostedOpenParams(r.Intent)
		if err != nil {
			return ErrStateBlocked
		}
		if p.RegistrationOrigin == "" {
			continue
		}
		if qualifyRegistrationPresentation(r.OperationID, p, byID[p.ParentOperationID], records) != nil {
			return ErrStateBlocked
		}
		if r.Intent.SourceDir != byID[p.ParentOperationID].Intent.SourceDir {
			return ErrStateBlocked
		}
		if p.RetryOfOperationID != "" {
			if successors[p.RetryOfOperationID] {
				return ErrStateBlocked
			}
			successors[p.RetryOfOperationID] = true
		}
	}
	return nil
}

// Read the parent and all child choices through one double-fenced scope. Missing
// children are historical absence, never an instruction to resume presentation.
func (e Engine) readRegistrationPresentation(ctx context.Context, source, id string, selection createPresentationSelection) (Receipt, *Receipt, error) {
	ns, err := ObserveNamespace(ctx, e, source)
	if err != nil {
		return Receipt{}, nil, err
	}
	raw, err := Discover(ctx, source)
	if err != nil {
		return Receipt{}, nil, err
	}
	first, err := readJoinedOperationScope(ns, raw.Repository, id)
	if err != nil {
		return Receipt{}, nil, err
	}
	_, _, records, _, err := readRegistryScope(ns)
	if err != nil {
		return Receipt{}, nil, err
	}
	last, err := readJoinedOperationScope(ns, raw.Repository, id)
	final, finalErr := ObserveNamespace(ctx, e, source)
	if err != nil || finalErr != nil || ns != final || first.digest != last.digest || !sameStateFile(first.file, last.file) || !reflect.DeepEqual(first.record, last.record) || ctx.Err() != nil {
		return Receipt{}, nil, ErrStaleReceipt
	}
	parent := last.record
	if parent.Intent.Action != registerExistingAction || !e.publicIntentRoots(Request{SourceDir: source}, parent.Intent) {
		return Receipt{}, nil, ErrOperationConflict
	}
	successors := map[string]bool{}
	params := map[string]hostedOpenParams{}
	for _, r := range records {
		if r.Intent.Action != hostedOpenAction {
			continue
		}
		p, err := decodeHostedOpenParams(r.Intent)
		if err != nil {
			return Receipt{}, nil, err
		}
		params[r.OperationID] = p
		if p.RegistrationOrigin == id {
			successors[p.RetryOfOperationID] = true
		}
	}
	var child, retained *Receipt
	for _, record := range records {
		p, ok := params[record.OperationID]
		if !ok || p.RegistrationOrigin != id {
			continue
		}
		r := record
		if selection.RecoveryAttemptID != "" && r.HostedOpen.Reconciliation != nil && r.HostedOpen.Reconciliation.Review.AttemptID == selection.RecoveryAttemptID {
			if retained != nil {
				return Receipt{}, nil, ErrStateBlocked
			}
			retained = &r
		}
		selected := !successors[r.OperationID]
		if selection.StageID != "" {
			selected = selection.StageID == r.OperationID
		}
		if selected {
			if child != nil {
				return Receipt{}, nil, ErrStateBlocked
			}
			child = &r
		}
	}
	if retained != nil {
		child = retained
	}
	return parent, child, nil
}

func registrationComposedReply(req Request, parent Receipt, child *Receipt, historical bool, err error) Response {
	r := publicReceiptReply(req, &parent, historical, err)
	phases := parent.Phases
	r.Phases, r.PresentationReceipt = &phases, child
	if child == nil {
		if r.Disposition == "succeeded" {
			r.Disposition = "partial"
			r.Error = &Error{"presentation_not_attempted", "Registration retained; missing presentation is never automatically resumed"}
		}
	} else {
		phases.Presentation = child.Phases.Presentation
		stage := publicReceiptReply(req, child, historical, err)
		if stage.Disposition != "succeeded" {
			r.Disposition, r.Error = stage.Disposition, stage.Error
		}
	}
	return r
}

func (e Engine) registrationOpenReply(ctx context.Context, req Request, expected Receipt, historical bool, resultErr error) Response {
	parent, child, err := e.readRegistrationPresentation(ctx, req.SourceDir, expected.OperationID, createPresentationSelection{})
	if err != nil || parent.IntentDigest != expected.IntentDigest {
		return registrationComposedReply(req, expected, nil, historical, ErrStateBlocked)
	}
	return registrationComposedReply(req, parent, child, historical, resultErr)
}

func (e Engine) continueRegistrationPresentation(ctx context.Context, req Request, parent Receipt) Response {
	p, err := decodeExistingRegistrationParams(parent.Intent)
	if err != nil {
		return e.registrationOpenReply(ctx, req, parent, false, err)
	}
	v := p.OriginalOpen.Presentation
	review, err := e.reviewHostedSelection(ctx, req.SourceDir, registrationPresentationID(parent.OperationID), parent.CheckoutID, hostDestination{v.AdapterID, v.EndpointID, v.HostInstance}, e.hosts, hostedOpenSelection{Mode: "create", RegistrationOrigin: parent.OperationID})
	if err == nil {
		_, err = e.applyHostedOpen(ctx, review, e.hosts)
	}
	return e.registrationOpenReply(ctx, req, parent, false, err)
}
