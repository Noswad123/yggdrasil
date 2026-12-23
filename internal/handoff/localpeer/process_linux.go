//go:build linux && (amd64 || arm64)

package localpeer

import (
	"context"
	"encoding/binary"
	"errors"
	"os"
	"os/exec"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

var _ [128 - int(unsafe.Sizeof(unix.Siginfo{}))]byte
var _ [int(unsafe.Sizeof(unix.Siginfo{})) - 128]byte

// Linux native LP64 siginfo's SIGCHLD union starts at byte16 (pid_t first).
// WNOWAIT preserves the owned child PID, including after leader exit, until all
// parent streams/operations are terminal. There must be no competing wait consumer
// or SIGCHLD auto-reaping policy. Other ABIs are not implemented.
func observeChild(pid int) (bool, error) {
	var info unix.Siginfo
	err := unix.Waitid(unix.P_PID, pid, &info, unix.WEXITED|unix.WNOHANG|unix.WNOWAIT, nil)
	if errors.Is(err, unix.EINTR) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if info.Signo == 0 {
		return false, nil
	}
	bytes := unsafe.Slice((*byte)(unsafe.Pointer(&info)), 128)
	observed := int(int32(binary.LittleEndian.Uint32(bytes[16:20])))
	if info.Signo != int32(unix.SIGCHLD) || observed != pid || info.Code < 1 || info.Code > 3 {
		return false, ErrProcess
	}
	return true, nil
}

type childObservation struct{}

func (*childObservation) observe(pid int) (bool, error) { return observeChild(pid) }

func observationAvailable() error {
	if _, err := observeChild(os.Getpid()); !errors.Is(err, unix.ECHILD) {
		return ErrUnsupported
	}
	return nil
}

func configurePinnedCommand(cmd *exec.Cmd, v *verifiedHelper) error {
	cmd.Path = "/proc/self/fd/3"
	cmd.ExtraFiles = []*os.File{v.file}
	return nil
}

func startProcess(ctx context.Context, p *Peer, args []string, budget time.Duration) (*processSession, error) {
	if ctx == nil || p == nil {
		return nil, ErrRequest
	}
	return startPinned(ctx, p.config, args,
		[]string{"PATH=/usr/bin:/bin", "LANG=C", "LC_ALL=C", "HOME=" + p.config.WorkDir, "TMPDIR=" + p.config.WorkDir, "XDG_CONFIG_HOME=" + p.config.WorkDir, "XDG_DATA_HOME=" + p.config.WorkDir, "XDG_STATE_HOME=" + p.config.WorkDir, "XDG_CACHE_HOME=" + p.config.WorkDir},
		"ygg-handoff-helper", budget)
}
