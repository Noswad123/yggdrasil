package worktree

import (
	"context"
	"errors"
	"path/filepath"
	"time"

	"yggdrasil/internal/store"
)

type DetailsSelection struct {
	SourceDir       string
	RepositoryID    string
	CommonDir       string
	SourceReference string
	Path            string
	CheckoutRef     string
	CheckoutID      *string
}

type PrivateFileStatus struct {
	Path  string
	State string
}
type PrivateFilesDetails struct {
	State string
	Files []PrivateFileStatus
}
type CheckoutDetails struct {
	Repository   Repository
	Checkout     Checkout
	PrivateFiles PrivateFilesDetails
}

// ReadCheckoutDetails is a native, read-only root/link metadata service. It
// grants no attachment authority and never projects historical receipt success.
func (e Engine) ReadCheckoutDetails(ctx context.Context, selection DetailsSelection) (CheckoutDetails, error) {
	return e.readCheckoutDetails(ctx, selection, store.ObserveStatus)
}

func (e Engine) readCheckoutDetails(ctx context.Context, selection DetailsSelection, observe func(context.Context, string, string) (store.StatusObservation, error)) (CheckoutDetails, error) {
	// Inventory Git readers have a two-second WaitDelay for inherited pipes.
	// Reserve that teardown allowance inside the ten-second service budget.
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	var err error
	e, err = e.normalizedRoots()
	if err != nil {
		return CheckoutDetails{}, ErrStateBlocked
	}
	if ctx.Err() != nil {
		return CheckoutDetails{}, ctx.Err()
	}
	for _, p := range []string{selection.SourceDir, selection.CommonDir, selection.Path} {
		if !validPathInput(p) || !filepath.IsAbs(p) || filepath.Clean(p) != p {
			return CheckoutDetails{}, ErrStateBlocked
		}
	}
	if selection.RepositoryID == "" || selection.SourceReference == "" {
		return CheckoutDetails{}, ErrStateBlocked
	}
	qualify := func() (Snapshot, Checkout, error) {
		raw, err := Discover(ctx, selection.SourceDir)
		if err != nil {
			return Snapshot{}, Checkout{}, ErrStateBlocked
		}
		view, err := e.registryView(ctx, raw)
		if err != nil {
			return Snapshot{}, Checkout{}, err
		}
		if err := e.detailsLifecycleRoots(ctx, selection.SourceDir); err != nil {
			return Snapshot{}, Checkout{}, err
		}
		if view.Repository.SourceDir != selection.SourceDir || view.Repository.CommonDir != selection.CommonDir || view.Repository.ID != selection.RepositoryID {
			return Snapshot{}, Checkout{}, ErrStateBlocked
		}
		sourceOK := false
		var target *Checkout
		for i := range view.Checkouts {
			c := &view.Checkouts[i]
			if c.Path == selection.SourceDir && c.Available && !c.Prunable && !c.Bare && c.CheckoutRef == selection.SourceReference {
				sourceOK = true
			}
			if c.Path == selection.Path {
				target = c
			}
		}
		if !sourceOK || target == nil || target.CheckoutRef != selection.CheckoutRef {
			return Snapshot{}, Checkout{}, ErrStateBlocked
		}
		if selection.CheckoutID != nil && (target.CheckoutID == nil || *target.CheckoutID != *selection.CheckoutID) {
			return Snapshot{}, Checkout{}, ErrStateBlocked
		}
		return view, *target, nil
	}
	view, target, err := qualify()
	if err != nil {
		if ctx.Err() != nil {
			return CheckoutDetails{}, ctx.Err()
		}
		return CheckoutDetails{}, err
	}
	private := PrivateFilesDetails{State: "unavailable"}
	if target.Available && !target.Prunable && !target.Bare && target.CheckoutRef != "" {
		observation, err := observe(ctx, target.Path, e.DataRoot)
		switch {
		case err == nil:
			private.State = observation.State
			for _, f := range observation.Files {
				private.Files = append(private.Files, PrivateFileStatus{Path: f.Path, State: f.State})
			}
		case errors.Is(err, store.ErrAttachmentBusy):
			private.State = "busy"
		case errors.Is(err, store.ErrAttachmentLimit):
			private.State = "limit"
		case errors.Is(err, store.ErrAttachmentBlocked), errors.Is(err, store.ErrAttachmentConsentChanged):
			private.State = "blocked"
		}
	}
	final, freshTarget, err := qualify()
	if ctx.Err() != nil {
		return CheckoutDetails{}, ctx.Err()
	}
	if err != nil {
		return CheckoutDetails{}, err
	}
	if final.Repository != view.Repository || freshTarget.CheckoutRef != target.CheckoutRef || (target.CheckoutID != nil && (freshTarget.CheckoutID == nil || *target.CheckoutID != *freshTarget.CheckoutID)) {
		return CheckoutDetails{}, ErrStateBlocked
	}
	freshTarget.Attachment, freshTarget.Host = "unknown", "unknown"
	return CheckoutDetails{Repository: final.Repository, Checkout: freshTarget, PrivateFiles: private}, nil
}

// The immutable namespace pins StateRoot, while execution records pin DataRoot.
// This is a refusal fence only: no historical outcome is projected into details.
func (e Engine) detailsLifecycleRoots(ctx context.Context, source string) error {
	ns, err := ObserveNamespace(ctx, e, source)
	if err == ErrNamespaceAbsent {
		return nil
	}
	if err != nil {
		return err
	}
	_, _, records, _, err := readRegistryScopeContext(ctx, ns)
	if err != nil {
		return err
	}
	for _, record := range records {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if record.Intent.StateRoot != e.StateRoot || record.Intent.DataRoot != e.DataRoot {
			return ErrStateBlocked
		}
	}
	check, err := ObserveNamespace(ctx, e, source)
	if err != nil {
		return err
	}
	if check != ns {
		return ErrStateBlocked
	}
	return nil
}
