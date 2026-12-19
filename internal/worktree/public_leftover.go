package worktree

import (
	"context"
	"reflect"
)

// A historical cleanup reply joins its origin, child and tombstone. Individually
// well-formed receipts do not prove that the retained recovery relation exists.
// This never authorizes a new effect or requalifies the old target for deletion.
func (e Engine) historicalRecoveryOrigin(ctx context.Context, source string, child Receipt) (Receipt, error) {
	if child.Removal == nil || child.Removal.SettledCreateDigest == "" {
		return Receipt{}, ErrOperationConflict
	}
	ns, err := ObserveNamespace(ctx, e, source)
	if err != nil {
		return Receipt{}, err
	}
	raw, err := Discover(ctx, source)
	if err != nil {
		return Receipt{}, err
	}
	first, err := readJoinedOperationScope(ns, raw.Repository, child.OperationID)
	if err != nil || !reflect.DeepEqual(first.record, child) {
		return Receipt{}, ErrStateBlocked
	}
	origin, err := readJoinedOperationScope(ns, raw.Repository, child.Removal.CreationOperationID)
	if err != nil {
		return Receipt{}, err
	}
	last, err := readJoinedOperationScope(ns, raw.Repository, child.OperationID)
	final, finalErr := ObserveNamespace(ctx, e, source)
	if err != nil || finalErr != nil || final != ns || ctx.Err() != nil || first.digest != last.digest || first.digest != origin.digest || !sameStateFile(first.file, last.file) {
		return Receipt{}, ErrStaleReceipt
	}
	return origin.record, nil
}
