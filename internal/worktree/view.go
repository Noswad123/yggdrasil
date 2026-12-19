package worktree

import (
	"context"
	"strconv"
)

func emptyRegistryView(repoID string) RegistryState {
	return RegistryState{Version: 1, RepoID: repoID, Entries: []CheckoutRegistration{}}
}

// projectRegistry qualifies UUIDs against current physical/Git observations. A
// retained historical registration never repairs a moved or replaced checkout.
func projectRegistry(raw Snapshot, registry RegistryState) Snapshot {
	view := raw
	view.Checkouts = append([]Checkout(nil), raw.Checkouts...)
	for i := range view.Checkouts {
		view.Checkouts[i].CheckoutID = nil
		for _, entry := range registry.Entries {
			c := &view.Checkouts[i]
			if !entry.Retired && c.Available && !c.Prunable && c.Path == entry.Path && c.CheckoutRef == entry.CheckoutRef {
				id := entry.ID
				c.CheckoutID = &id
				break
			}
		}
	}
	view.Revision = digest("worktree_inventory_v1", raw.Revision, registry.NamespaceID, registry.ID, strconv.FormatUint(registry.Revision, 10))
	return view
}

func (e Engine) registryView(ctx context.Context, raw Snapshot) (Snapshot, error) {
	for attempt := 0; attempt < 3; attempt++ {
		registry, err := ObserveRegistry(ctx, e, raw.Repository.SourceDir)
		if err == ErrNamespaceAbsent {
			registry = emptyRegistryView(raw.Repository.ID)
		} else if err != nil {
			return Snapshot{}, err
		}
		fresh, err := Discover(ctx, raw.Repository.SourceDir)
		if err != nil {
			return Snapshot{}, ErrStateBlocked
		}
		if fresh.Repository != raw.Repository || fresh.Revision != raw.Revision {
			raw = fresh
			continue
		}
		check, err := ObserveRegistry(ctx, e, raw.Repository.SourceDir)
		if err == ErrNamespaceAbsent {
			check = emptyRegistryView(raw.Repository.ID)
		} else if err != nil {
			return Snapshot{}, err
		}
		if registry.NamespaceID != check.NamespaceID || registry.ID != check.ID || registry.Revision != check.Revision {
			continue
		}
		if registry.RepoID != raw.Repository.ID {
			return Snapshot{}, ErrStateBlocked
		}
		return projectRegistry(raw, check), nil
	}
	return Snapshot{}, ErrOperationBusy
}
