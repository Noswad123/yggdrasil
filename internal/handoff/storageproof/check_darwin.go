//go:build darwin

package storageproof

import (
	"context"
	"errors"
	"os/exec"
	"time"

	"golang.org/x/sys/unix"
)

type capped struct {
	data     []byte
	exceeded bool
}

func (c *capped) Write(data []byte) (int, error) {
	n := len(data)
	left := MaxMetadataBytes - len(c.data)
	if n > left {
		c.exceeded = true
		data = data[:left]
	}
	c.data = append(c.data, data...)
	return n, nil
}

// Check reads only bounded native storage metadata for an existing local path.
// It does not create a root, authorize source access or reserve physical space.
func Check(ctx context.Context, path string) (Info, error) {
	if ctx == nil {
		return Info{}, errors.New("storage context required")
	}
	if err := ctx.Err(); err != nil {
		return Info{}, err
	}
	var state unix.Statfs_t
	if err := unix.Statfs(path, &state); err != nil {
		return Info{}, errors.New("storage filesystem unavailable")
	}
	return VerifyMetadata(ctx, unix.ByteSliceToString(state.Fstypename[:]), unix.ByteSliceToString(state.Mntonname[:]),
		func(ctx context.Context, args ...string) ([]byte, error) {
			ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, "/usr/sbin/diskutil", args...)
			cmd.Env = []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin", "LANG=C", "LC_ALL=C"}
			cmd.WaitDelay = 2 * time.Second
			out, stderr := &capped{}, &capped{}
			cmd.Stdout = out
			cmd.Stderr = stderr
			if err := cmd.Run(); err != nil || out.exceeded || stderr.exceeded {
				return nil, errors.New("bounded storage metadata read failed")
			}
			return out.data, nil
		})
}

func FreeBytes(path string) (uint64, error) {
	var state unix.Statfs_t
	if err := unix.Statfs(path, &state); err != nil || state.Bsize <= 0 {
		return 0, errors.New("storage capacity unavailable")
	}
	blocks, size := uint64(state.Bavail), uint64(state.Bsize)
	if blocks > ^uint64(0)/size {
		return 0, errors.New("storage capacity overflow")
	}
	return blocks * size, nil
}
