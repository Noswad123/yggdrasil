//go:build linux

package store

import (
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

func reviewedTrackVersion(st os.FileInfo) (trackSourceVersion, error) {
	s, ok := st.Sys().(*syscall.Stat_t)
	if !ok || s.Uid != uint32(os.Geteuid()) || s.Nlink != 1 || !st.Mode().IsRegular() || st.Mode()&0111 != 0 || st.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 {
		return trackSourceVersion{}, ErrAttachmentBlocked
	}
	id, err := guardIdentity(st)
	return trackSourceVersion{id, st.Mode(), st.Size(), st.ModTime().UnixNano(), int64(s.Ctim.Sec), int64(s.Ctim.Nsec), uint64(s.Dev)}, err
}

func reviewedTrackDevice(st os.FileInfo) (uint64, error) {
	s, ok := st.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, ErrAttachmentBlocked
	}
	return uint64(s.Dev), nil
}

// No copy/delete fallback, including on EXDEV or unsupported filesystems.
func reviewedTrackRenameOriginal(source, backup string) error {
	return unix.Renameat2(unix.AT_FDCWD, source, unix.AT_FDCWD, backup, unix.RENAME_NOREPLACE)
}
