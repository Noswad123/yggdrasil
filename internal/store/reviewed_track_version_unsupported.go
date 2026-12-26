//go:build !linux && !darwin

package store

import "os"

func reviewedTrackVersion(os.FileInfo) (trackSourceVersion, error) {
	return trackSourceVersion{}, ErrAttachmentBlocked
}
func reviewedTrackDevice(os.FileInfo) (uint64, error) { return 0, ErrAttachmentBlocked }

func reviewedTrackRenameOriginal(string, string) error { return ErrAttachmentBlocked }
