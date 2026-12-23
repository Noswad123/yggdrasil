//go:build linux && (amd64 || arm64)

package main

import (
	"context"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// cleanupOwnedRun is called only after every fixture/native call has returned.
// A complete metadata-only scan precedes the first unlink. Failure after that
// point is unconfirmed cleanup, not a promise of rollback or of an intact tree.
func cleanupOwnedRun(ctx context.Context, run *ownedRun) (err error) {
	if run == nil {
		return errCleanup
	}
	type node struct {
		file   *os.File
		id     objectID
		parent int
		name   string
	}
	var nodes []node
	defer func() {
		for i := len(nodes) - 1; i >= 0; i-- {
			if nodes[i].file != nil {
				err = errors.Join(err, nodes[i].file.Close())
			}
		}
		if run.root != nil {
			err = errors.Join(err, run.root.Close())
			run.root = nil
		}
		if run.parent != nil {
			err = errors.Join(err, run.parent.Close())
			run.parent = nil
		}
		if err != nil {
			err = errors.Join(errCleanup, err)
		}
	}()
	if ctx == nil || run.parent == nil || run.root == nil || run.parent == run.root ||
		run.rootID.Ino == 0 || run.rootID.Mount == 0 || run.parentID.Ino == 0 ||
		run.parentID.Mount == 0 || run.rootID.Ino == run.parentID.Ino ||
		run.Parent != run.parentRef.Path || run.parentRef.Identity != rootIdentity(run.parentID) ||
		run.Path != filepath.Join(run.Parent, run.Name) ||
		len(run.Name) != 35 || !strings.HasPrefix(run.Name, "dq-") {
		return errCleanup
	}
	if _, e := hex.DecodeString(run.Name[3:]); e != nil {
		return errCleanup
	}
	if e := ctx.Err(); e != nil {
		return e
	}
	if e := checkRunBinding(ctx, run); e != nil {
		return e
	}
	if run.rootID.Dev != run.parentID.Dev || run.rootID.Mount != run.parentID.Mount {
		return errCleanup
	}

	// O_PATH obtains leaf metadata without reading data or opening a FIFO/device.
	open := func(parent *os.File, name string, directory bool) (*os.File, objectID, error) {
		fd, e := unix.Openat(int(parent.Fd()), name, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if e != nil {
			return nil, objectID{}, e
		}
		f := os.NewFile(uintptr(fd), "qualification-cleanup-metadata")
		s, e := object(f)
		if e != nil || !directory {
			return f, s, e
		}
		if !privateDirectory(s) || s.Dev != run.rootID.Dev || s.Mount != run.rootID.Mount {
			return f, s, errCleanup
		}
		fd, e = unix.Openat(int(parent.Fd()), name, rootFlags, 0)
		closeErr := f.Close()
		if e != nil {
			return nil, objectID{}, errors.Join(e, closeErr)
		}
		f = os.NewFile(uintptr(fd), "qualification-cleanup-directory")
		current, statErr := object(f)
		if statErr != nil || closeErr != nil || current != s {
			return f, current, errors.Join(errCleanup, statErr, closeErr)
		}
		return f, s, nil
	}
	var total int64
	var scan func(*os.File, string, string, int, int) error
	scan = func(parent *os.File, name, relative string, parentIndex, depth int) error {
		if e := ctx.Err(); e != nil {
			return e
		}
		if depth > 16 || len(nodes) >= 512 {
			return errCleanup
		}
		rule, ok := run.allowed[relative]
		if !ok {
			return errCleanup
		}
		f, s, e := open(parent, name, rule.Directory)
		if f != nil {
			nodes = append(nodes, node{f, s, parentIndex, name})
		}
		if e != nil {
			return e
		}
		index := len(nodes) - 1
		if s.Dev != run.rootID.Dev || s.Mount != run.rootID.Mount || s.UID != run.rootID.UID || s.UID != uint32(os.Geteuid()) {
			return errCleanup
		}
		if rule.Directory {
			if s.Mode != unix.S_IFDIR|0700 {
				return errCleanup
			}
		} else {
			if s.Mode != unix.S_IFREG|0600 && !(rule.Executable && s.Mode == unix.S_IFREG|0700) || s.Links != 1 || s.Size < 0 || s.Size > (4<<20)-total {
				return errCleanup
			}
			total += s.Size
		}
		if relative == "." && (!rule.Directory || !objectIdentity(s, run.rootID)) {
			return errCleanup
		}
		origin, recorded := run.origins[relative]
		if !recorded || !objectIdentity(s, origin) || !rule.Directory && s != origin {
			return errCleanup
		}
		if rule.Directory {
			names, readErr := f.Readdirnames(513)
			if readErr != nil && readErr != io.EOF || len(names) > 512 {
				return errCleanup
			}
			for _, child := range names {
				if child == "." || child == ".." || strings.Contains(child, "/") {
					return errCleanup
				}
				next := child
				if relative != "." {
					next = relative + "/" + child
				}
				if e := scan(f, child, next, index, depth+1); e != nil {
					return e
				}
			}
			if readErr != io.EOF {
				more, e := f.Readdirnames(1)
				if len(more) != 0 || e != io.EOF {
					return errCleanup
				}
			}
		}
		after, e := object(f)
		if e != nil || after != s {
			return errCleanup
		}
		return nil
	}
	if e := scan(run.parent, run.Name, ".", -1, 0); e != nil {
		return e
	}
	if e := checkRunBinding(ctx, run); e != nil {
		return e
	}

	// Validate both held objects and their current names, including every ancestor.
	// Directory timestamps, size and link counts legitimately change as we unlink.
	validate := func(index int) error {
		if e := ctx.Err(); e != nil {
			return e
		}
		if e := checkRunBinding(ctx, run); e != nil {
			return e
		}
		for index >= 0 {
			n := &nodes[index]
			s, e := object(n.file)
			if e != nil || !objectIdentity(s, n.id) || n.id.Mode&unix.S_IFMT != unix.S_IFDIR && s != n.id {
				return errCleanup
			}
			parent := run.parent
			if n.parent >= 0 {
				parent = nodes[n.parent].file
			}
			f, named, e := open(parent, n.name, false)
			var closeErr error
			if f != nil {
				closeErr = f.Close()
			}
			if e != nil || closeErr != nil || !objectIdentity(named, n.id) || n.id.Mode&unix.S_IFMT != unix.S_IFDIR && named != n.id {
				return errCleanup
			}
			index = n.parent
		}
		return nil
	}
	// Recheck all snapshots before committing to even the first deletion.
	for index := range nodes {
		if e := validate(index); e != nil {
			return e
		}
	}
	for index := len(nodes) - 1; index > 0; index-- {
		if e := validate(index); e != nil {
			return e
		}
		n := &nodes[index]
		flags := 0
		if n.id.Mode&unix.S_IFMT == unix.S_IFDIR {
			if e := emptyDirectory(n.file); e != nil {
				return e
			}
			flags = unix.AT_REMOVEDIR
		}
		closeErr := n.file.Close()
		n.file = nil
		if closeErr != nil {
			return closeErr
		}
		if e := ctx.Err(); e != nil {
			return e
		}
		if e := unix.Unlinkat(int(nodes[n.parent].file.Fd()), n.name, flags); e != nil {
			return e
		}
	}
	if e := validate(0); e != nil {
		return e
	}
	if e := emptyDirectory(nodes[0].file); e != nil {
		return e
	}
	if e := emptyDirectory(run.root); e != nil {
		return e
	}
	if e := checkRunBinding(ctx, run); e != nil {
		return e
	}
	closeErr := nodes[0].file.Close()
	nodes[0].file = nil
	if closeErr != nil {
		return closeErr
	}
	closeErr = run.root.Close()
	run.root = nil
	if closeErr != nil {
		return closeErr
	}
	if e := ctx.Err(); e != nil {
		return e
	}
	if e := unix.Unlinkat(int(run.parent.Fd()), run.Name, unix.AT_REMOVEDIR); e != nil {
		return e
	}
	if e := run.parent.Sync(); e != nil {
		return e
	}
	var s unix.Stat_t
	if e := unix.Fstatat(int(run.parent.Fd()), run.Name, &s, unix.AT_SYMLINK_NOFOLLOW); e != unix.ENOENT {
		return errCleanup
	}
	return ctx.Err()
}
