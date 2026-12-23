//go:build linux && (amd64 || arm64)

package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/destination"
)

const rootFlags = unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC | unix.O_NONBLOCK

func object(file *os.File) (objectID, error) {
	var s unix.Stat_t
	var x unix.Statx_t
	const mask = unix.STATX_TYPE | unix.STATX_MODE | unix.STATX_INO | unix.STATX_UID | unix.STATX_GID | unix.STATX_MNT_ID
	if unix.Fstat(int(file.Fd()), &s) != nil || unix.Statx(int(file.Fd()), "", unix.AT_EMPTY_PATH|unix.AT_SYMLINK_NOFOLLOW, mask, &x) != nil || x.Mask&mask != mask || x.Mnt_id == 0 {
		return objectID{}, errRefused
	}
	if uint64(s.Dev) != unix.Mkdev(x.Dev_major, x.Dev_minor) || s.Ino != x.Ino || s.Uid != x.Uid || s.Gid != x.Gid || s.Mode != uint32(x.Mode) {
		return objectID{}, errRefused
	}
	return objectID{uint64(s.Dev), s.Ino, x.Mnt_id, s.Uid, s.Gid, s.Mode, uint64(s.Nlink), s.Size, int64(s.Mtim.Sec), int64(s.Mtim.Nsec), int64(s.Ctim.Sec), int64(s.Ctim.Nsec)}, nil
}
func objectIdentity(a, b objectID) bool {
	return a.Dev == b.Dev && a.Ino == b.Ino && a.Mount == b.Mount && a.UID == b.UID && a.GID == b.GID && a.Mode == b.Mode
}
func rootIdentity(s objectID) string { return fmt.Sprintf("%x:%x:%x", s.Dev, s.Ino, s.Mount) }
func privateDirectory(s objectID) bool {
	return s.UID == uint32(os.Geteuid()) && s.Mode == unix.S_IFDIR|0700
}

func pinRoot(ctx context.Context, name, expected string) (file *os.File, state objectID, err error) {
	i, err := destination.InspectRoot(ctx, name)
	if err != nil {
		return nil, objectID{}, err
	}
	ref := i.Ref()
	if expected != "" && ref.Identity != expected {
		i.Close()
		return nil, objectID{}, errRefused
	}
	fd, openErr := unix.Open(name, rootFlags, 0)
	closeErr := i.Close()
	if openErr != nil {
		return nil, objectID{}, errRefused
	}
	file = os.NewFile(uintptr(fd), "qualification-root")
	held := file
	defer func() {
		if err != nil {
			held.Close()
			file = nil
		}
	}()
	state, err = object(file)
	if err != nil {
		return nil, objectID{}, err
	}
	if closeErr != nil || !privateDirectory(state) || rootIdentity(state) != ref.Identity {
		return nil, objectID{}, errRefused
	}
	if err := ctx.Err(); err != nil {
		return nil, objectID{}, err
	}
	return file, state, nil
}

func emptyDirectory(file *os.File) error {
	fd, err := unix.Openat(int(file.Fd()), ".", rootFlags, 0)
	if err != nil {
		return errRefused
	}
	copy := os.NewFile(uintptr(fd), "qualification-empty-check")
	names, readErr := copy.Readdirnames(1)
	closeErr := copy.Close()
	if len(names) != 0 || readErr != io.EOF || closeErr != nil {
		return errRefused
	}
	return nil
}

func emptyExport() handoff.Export {
	return handoff.Export{Contract: handoff.Contract, Version: handoff.Version, OperationID: "11111111-1111-4111-8111-111111111111", WorkspaceID: "22222222-2222-4222-8222-222222222222", Incarnation: "33333333-3333-4333-8333-333333333333", PolicyDigest: strings.Repeat("a", 64), Files: []handoff.File{}}
}

func nativePreflight(ctx context.Context, name, profile string) (result observation, err error) {
	if ctx == nil || profileName(profile) == "" {
		return observation{}, errRefused
	}
	root, state, err := pinRoot(ctx, name, "")
	if err != nil {
		return observation{}, err
	}
	defer func() {
		if root.Close() != nil && err == nil {
			result = observation{}
			err = errRefused
		}
	}()
	if err := emptyDirectory(root); err != nil {
		return observation{}, err
	}
	i, err := destination.InspectRoot(ctx, name)
	if err != nil {
		return observation{}, err
	}
	defer i.Close()
	if i.Ref().Identity != rootIdentity(state) {
		return observation{}, errRefused
	}
	m := emptyExport()
	digest, err := m.Digest()
	if err != nil {
		return observation{}, err
	}
	a, err := destination.OpenApproved(ctx, i, m, destination.Approval{Approved: true, Quiescent: true, Root: i.Ref(), ManifestDigest: digest, DestinationPolicyDigest: destination.PolicyDigest()})
	if err != nil {
		return observation{}, err
	}
	snapshot := a.Snapshot()
	closeErr := a.Close()
	if closeErr != nil || snapshot.Filesystem != profile || snapshot.Profile != profileName(profile) || snapshot.Root.Identity != rootIdentity(state) {
		return observation{}, errRefused
	}
	if err := emptyDirectory(root); err != nil {
		return observation{}, err
	}
	current, err := object(root)
	if err != nil || !objectIdentity(current, state) {
		return observation{}, errRefused
	}
	i, err = destination.InspectRoot(ctx, name)
	if err != nil {
		return observation{}, err
	}
	same := i.Ref().Identity == rootIdentity(state)
	closeErr = i.Close()
	if !same || closeErr != nil {
		return observation{}, errRefused
	}
	return observation{RootIdentity: rootIdentity(state), Filesystem: snapshot.Filesystem, Profile: snapshot.Profile, InodeAccounting: snapshot.InodeAccounting}, ctx.Err()
}

func createOwnedRun(ctx context.Context, o options) (*ownedRun, error) {
	return createRunWith(ctx, o, nativePreflight)
}
func createRunWith(ctx context.Context, o options, preflight func(context.Context, string, string) (observation, error)) (run *ownedRun, err error) {
	if !o.Run || !o.Quiescent || o.DestinationPolicy != destination.PolicyDigest() || o.StagingPolicy != destination.StagingPolicyDigest() {
		return nil, errRefused
	}
	obs, err := preflight(ctx, o.Root, o.Profile)
	if err != nil {
		return nil, err
	}
	if obs.RootIdentity != o.RootIdentity || obs.Filesystem != o.Profile || obs.Profile != profileName(o.Profile) {
		return nil, errRefused
	}
	parent, state, err := pinRoot(ctx, o.Root, o.RootIdentity)
	if err != nil {
		return nil, err
	}
	created := false
	defer func() {
		if !created {
			err = errors.Join(err, parent.Close())
		}
	}()
	if err := emptyDirectory(parent); err != nil {
		return nil, err
	}
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		return nil, errRefused
	}
	random[6] = (random[6] & 15) | 64
	random[8] = (random[8] & 63) | 128
	name := "dq-" + hex.EncodeToString(random[:])
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := unix.Mkdirat(int(parent.Fd()), name, 0700); err != nil {
		return nil, errRefused
	}
	created = true
	run = &ownedRun{Parent: o.Root, Name: name, Path: filepath.Join(o.Root, name), profile: o.Profile, parent: parent, parentRef: destination.RootRef{Path: o.Root, Identity: o.RootIdentity}, parentID: state, allowed: map[string]pathRule{".": {Directory: true}}}
	fd, err := unix.Openat(int(parent.Fd()), name, rootFlags, 0)
	if err != nil {
		return run, errRefused
	}
	run.root = os.NewFile(uintptr(fd), "qualification-run")
	run.rootID, err = object(run.root)
	if err != nil || !privateDirectory(run.rootID) || run.rootID.Dev != state.Dev || run.rootID.Mount != state.Mount {
		return run, errRefused
	}
	run.origins = map[string]objectID{".": run.rootID}
	if run.root.Sync() != nil || parent.Sync() != nil {
		return run, errRefused
	}
	return run, ctx.Err()
}

func (r *ownedRun) allow(relative string, rule pathRule) error {
	if r == nil || relative == "." || len(r.allowed) >= 512 || len(strings.Split(relative, "/")) > 16 || handoff.ValidatePaths([]string{relative}) != nil {
		return errRefused
	}
	if previous, exists := r.allowed[relative]; exists {
		if previous != rule {
			return errRefused
		}
		return nil
	}
	r.allowed[relative] = rule
	return nil
}
func (r *ownedRun) makeDir(ctx context.Context, name string) (string, error) {
	if r == nil || r.root == nil || strings.Contains(name, "/") || r.allow(name, pathRule{Directory: true}) != nil {
		return "", errRefused
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := checkRunBinding(ctx, r); err != nil {
		return "", err
	}
	if unix.Mkdirat(int(r.root.Fd()), name, 0700) != nil {
		return "", errRefused
	}
	fd, err := unix.Openat(int(r.root.Fd()), name, rootFlags, 0)
	if err != nil {
		return "", errRefused
	}
	file := os.NewFile(uintptr(fd), "qualification-fixture-root")
	state, err := object(file)
	closeErr := file.Close()
	if err != nil || closeErr != nil || !privateDirectory(state) || state.Dev != r.rootID.Dev || state.Mount != r.rootID.Mount {
		return "", errRefused
	}
	if r.origins == nil {
		return "", errRefused
	}
	r.origins[name] = state
	return filepath.Join(r.Path, name), nil
}

// Seal trusted fixture evidence, not a cleanup-time occupant of an allowed name.
func (r *ownedRun) recordOrigin(relative string, file *os.File) error {
	if r.origins == nil {
		return errRefused
	}
	if relative == "" {
		relative = "."
	}
	state, err := object(file)
	if err != nil {
		return err
	}
	if state.Dev != r.rootID.Dev || state.Mount != r.rootID.Mount || state.UID != r.rootID.UID {
		return errRefused
	}
	if previous, exists := r.origins[relative]; exists {
		if state.Mode&unix.S_IFMT == unix.S_IFDIR {
			if !objectIdentity(state, previous) {
				return errRefused
			}
		} else if state != previous {
			return errRefused
		}
	} else {
		r.origins[relative] = state
	}
	return nil
}

func checkRunBinding(ctx context.Context, r *ownedRun) error {
	if r == nil || r.parent == nil || r.root == nil || r.rootID.Ino == 0 {
		return errCleanup
	}
	parent, err := object(r.parent)
	if err != nil || !objectIdentity(parent, r.parentID) || !privateDirectory(parent) {
		return errCleanup
	}
	i, err := destination.InspectRoot(ctx, r.Parent)
	if err != nil {
		return errCleanup
	}
	same := i.Ref() == r.parentRef
	closeErr := i.Close()
	if !same || closeErr != nil {
		return errCleanup
	}
	fd, err := unix.Openat(int(r.parent.Fd()), r.Name, rootFlags, 0)
	if err != nil {
		return errCleanup
	}
	file := os.NewFile(uintptr(fd), "qualification-run-binding")
	named, err := object(file)
	closeErr = file.Close()
	held, heldErr := object(r.root)
	if err != nil || heldErr != nil || closeErr != nil || !objectIdentity(named, r.rootID) || !objectIdentity(held, r.rootID) || !privateDirectory(held) {
		return errCleanup
	}
	return ctx.Err()
}
