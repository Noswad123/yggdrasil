//go:build linux && (amd64 || arm64)

package destination

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"

	"yggdrasil/internal/handoff"
)

func publishStageReady(ctx context.Context, ns *os.File, data []byte, root rootSignature, proc *os.File, ops stageIO, buffer []byte, checkpoint func(string) error) (state stageState, published bool, err error) {
	defer func() {
		if err == nil && ctx != nil {
			err = ctx.Err()
		}
		if err != nil {
			state = stageState{}
			if published {
				err = errors.Join(ErrPublication, err)
			}
		}
	}()
	if ctx == nil || ns == nil || proc == nil || len(buffer) == 0 {
		return stageState{}, false, ErrUnsafe
	}
	if err := ctx.Err(); err != nil {
		return stageState{}, false, err
	}
	const stage = ".ready-staging.json"
	const ready = "ready.json"
	sum := sha256.Sum256(data)
	control := handoff.File{Path: stage, Size: int64(len(data)), SHA256: hex.EncodeToString(sum[:]), Mode: handoff.Regular}
	created, err := createStageRecord(ns, stage, data, root, ops)
	if err != nil {
		return stageState{}, false, err
	}
	if err := verifyStageRegular(ctx, ns, stage, created, control, root, proc, ops, buffer, true); err != nil {
		return stageState{}, false, err
	}
	if ops.sync(ns) != nil {
		return stageState{}, false, ErrIO
	}
	check := func(name string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if checkpoint != nil {
			if err := checkpoint(name); err != nil {
				return err
			}
		}
		return ctx.Err()
	}
	if err := check("before_link"); err != nil {
		return stageState{}, false, err
	}
	if err := verifyStageRegular(ctx, ns, stage, created, control, root, proc, ops, buffer, true); err != nil {
		return stageState{}, false, err
	}
	pinned, before, err := stageObjectAt(ns, stage)
	if err != nil {
		return stageState{}, false, err
	}
	defer func() {
		if ops.close(pinned) != nil {
			err = errors.Join(err, ErrIO)
		}
	}()
	if before != created {
		return stageState{}, false, ErrChanged
	}
	if err := ctx.Err(); err != nil {
		return stageState{}, false, err
	}
	if ops.link(int(ns.Fd()), stage, int(ns.Fd()), ready, 0) != nil {
		return stageState{}, false, ErrIO
	}
	published = true
	// Only our link/unlink may relax ctime and link count. All other fields
	// remain the creation record; neither name can supply a new identity.
	transition := func(current stageState, links uint64) bool {
		if current.links != links {
			return false
		}
		current.links = created.links
		current.ctSec, current.ctNS = created.ctSec, created.ctNS
		return current == created
	}
	linked, err := stageStateOf(pinned)
	if err != nil {
		return stageState{}, published, err
	}
	if !transition(linked, 2) {
		return stageState{}, published, ErrChanged
	}
	if err := check("after_link"); err != nil {
		return stageState{}, published, err
	}
	// O_PATH avoids opening a substituted FIFO, device or symlink for data.
	// Keep the original inode pinned until all publication work has finished.
	for _, name := range []string{stage, ready} {
		meta, current, err := stageObjectAt(ns, name)
		if err != nil {
			return stageState{}, published, err
		}
		closeErr := ops.close(meta)
		if closeErr != nil {
			return stageState{}, published, ErrIO
		}
		if current != linked {
			return stageState{}, published, ErrChanged
		}
	}
	current, err := stageStateOf(pinned)
	if err != nil {
		return stageState{}, published, err
	}
	if current != linked {
		return stageState{}, published, ErrChanged
	}
	if err := ctx.Err(); err != nil {
		return stageState{}, published, err
	}
	if ops.unlink(int(ns.Fd()), stage, 0) != nil {
		return stageState{}, published, ErrIO
	}
	final, err := stageStateOf(pinned)
	if err != nil {
		return stageState{}, published, err
	}
	if !transition(final, 1) {
		return stageState{}, published, ErrChanged
	}
	if err := check("after_unlink"); err != nil {
		return stageState{}, published, err
	}
	control.Path = ready
	if err := verifyStageRegular(ctx, ns, ready, final, control, root, proc, ops, buffer, true); err != nil {
		return stageState{}, published, err
	}
	if ops.sync(ns) != nil {
		return stageState{}, published, ErrIO
	}
	if err := verifyStageRegular(ctx, ns, ready, final, control, root, proc, ops, buffer, true); err != nil {
		return stageState{}, published, err
	}
	return final, published, ctx.Err()
}
