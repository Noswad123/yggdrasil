//go:build linux

package payload

import (
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

func exportNativeState(s unix.Stat_t) exportState {
	return exportState{dev: uint64(s.Dev), ino: s.Ino, links: uint64(s.Nlink), size: s.Size, mode: s.Mode, uid: s.Uid, gid: s.Gid, mtime: s.Mtim, ctime: s.Ctim}
}

// O_PATH never invokes a leaf's data-open handler. Validate type/mode/links/
// owner/device/size before reopening only our still-owned pin through own procfs.
func exportPin(parent *os.File, name string) (*os.File, exportState, error) {
	fd, err := unix.Openat(int(parent.Fd()), name, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, exportState{}, err
	}
	file := os.NewFile(uintptr(fd), "retained-metadata")
	state, err := exportStat(file)
	return file, state, err
}

func exportData(_ *exportLeaf, pin *os.File) (*os.File, error) {
	fd, err := unix.Open(fmt.Sprintf("/proc/self/fd/%d", pin.Fd()), unix.O_RDONLY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), "retained-data"), nil
}
