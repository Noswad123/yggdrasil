package worktree

import (
	"context"
	"reflect"
	"time"
)

// Historical lookup validates the complete retained join, not just one receipt.
// It never qualifies the current target or grants authority to resume a stage.
func (e Engine) readHistoricalOperation(ctx context.Context, source, id string) (Receipt, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if !uuidPattern.MatchString(id) || !validPathInput(source) {
		return Receipt{}, ErrOperationConflict
	}
	e, err := e.normalizedRoots()
	if err != nil {
		return Receipt{}, err
	}
	ns, err := ObserveNamespace(ctx, e, source)
	if err == ErrNamespaceAbsent {
		return Receipt{}, ErrOperationNotFound
	}
	if err != nil {
		return Receipt{}, err
	}
	raw, err := Discover(ctx, source)
	if err != nil {
		return Receipt{}, err
	}
	if raw.Repository.SourceDir != source || raw.Repository.ID != ns.RepoID || raw.Repository.CommonDir != ns.CommonDir {
		return Receipt{}, ErrOperationConflict
	}
	first, firstErr := readJoinedOperationScope(ns, raw.Repository, id)
	if firstErr != nil && firstErr != ErrOperationNotFound {
		return Receipt{}, firstErr
	}
	last, lastErr := readJoinedOperationScope(ns, raw.Repository, id)
	if lastErr != nil && lastErr != ErrOperationNotFound {
		return Receipt{}, lastErr
	}
	final, err := ObserveNamespace(ctx, e, source)
	if err != nil || final != ns || ctx.Err() != nil {
		return Receipt{}, ErrStaleReceipt
	}
	// Both missing-key reads still validate all other records and their joins.
	if firstErr == ErrOperationNotFound && lastErr == ErrOperationNotFound {
		return Receipt{}, ErrOperationNotFound
	}
	if firstErr != nil || lastErr != nil || first.digest != last.digest || !sameStateFile(first.file, last.file) || !reflect.DeepEqual(first.record, last.record) {
		return Receipt{}, ErrStaleReceipt
	}
	if !e.publicIntentRoots(Request{SourceDir: source}, last.record.Intent) {
		return Receipt{}, ErrOperationConflict
	}
	return last.record, nil
}
