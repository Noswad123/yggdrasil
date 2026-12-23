//go:build darwin && arm64

package localpeer

import (
	"errors"
	"os"
	"os/exec"

	"golang.org/x/sys/unix"
)

type childObservation struct {
	start unix.Timeval
}

// XNU bsd/sys/proc.h defines SIDL=1, SRUN=2, SSLEEP=3, SSTOP=4,
// SZOMB=5. Only these live states and the unreaped zombie are accepted.
// Snapshots never consume status. Sole Cmd.Wait ownership and no SIGCHLD
// auto-reaping are prerequisites, just as for Linux's WNOWAIT observer.
// Native kernel visibility/privacy semantics still require qualification.
func (o *childObservation) snapshot(pid int, k *unix.KinfoProc) (bool, error) {
	if k == nil || k.Proc.P_pid != int32(pid) || k.Eproc.Ppid != int32(os.Getpid()) || k.Eproc.Pgid != int32(pid) {
		return false, unix.ECHILD
	}
	start := k.Proc.P_starttime
	if start.Sec <= 0 || start.Usec < 0 || start.Usec >= 1000000 || (o.start != (unix.Timeval{}) && o.start != start) {
		return false, unix.ECHILD
	}
	switch k.Proc.P_stat {
	case 1, 2, 3, 4, 5:
	default:
		return false, unix.ECHILD
	}
	o.start = start
	return k.Proc.P_stat == 5, nil
}

func (o *childObservation) observe(pid int) (bool, error) {
	k, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		// x/sys reports EIO for a short/empty record (including a missing PID).
		// Neither that nor ESRCH establishes continued ownership: fail closed
		// without later numeric signals. Other query failures do not reap our
		// sole-waiter child and retain the common final-stop/Wait fallback.
		if errors.Is(err, unix.ESRCH) || errors.Is(err, unix.EIO) {
			return false, unix.ECHILD
		}
		return false, err
	}
	return o.snapshot(pid, k)
}

func observationAvailable() error {
	// A self snapshot tests facility access, not child ownership. In particular,
	// Darwin sysctl is not expected to implement Linux waitid's ECHILD probe.
	k, err := unix.SysctlKinfoProc("kern.proc.pid", os.Getpid())
	if err != nil {
		return errors.Join(ErrUnsupported, err)
	}
	if k == nil || k.Proc.P_pid != int32(os.Getpid()) || k.Proc.P_starttime.Sec <= 0 || k.Proc.P_starttime.Usec < 0 || k.Proc.P_starttime.Usec >= 1000000 {
		return ErrUnsupported
	}
	switch k.Proc.P_stat {
	case 1, 2, 3, 4:
		return nil
	default:
		return ErrUnsupported
	}
}

func configurePinnedCommand(cmd *exec.Cmd, v *verifiedHelper) error {
	if err := observationAvailable(); err != nil {
		return err
	}
	// Darwin has no Linux /proc descriptor execution. The verifier's named
	// path and its ancestors require stable writers through exec and beyond.
	cmd.Path = v.helperPath
	return nil
}
