//go:build darwin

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
	return trackSourceVersion{id, st.Mode(), st.Size(), st.ModTime().UnixNano(), s.Ctimespec.Sec, s.Ctimespec.Nsec, uint64(s.Dev)}, err
}

func reviewedTrackDevice(st os.FileInfo) (uint64, error) {
	s, ok := st.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, ErrAttachmentBlocked
	}
	return uint64(s.Dev), nil
}

func reviewedTrackRenameOriginal(source, backup string) error {
	return unix.RenamexNp(source, backup, unix.RENAME_EXCL)
}
