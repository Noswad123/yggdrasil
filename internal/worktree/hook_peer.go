package worktree

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"os/exec"
	"time"

	"yggdrasil/internal/hookbridge"
)

type hookExecutable struct {
	Path     string
	Identity string
	Digest   string
	Size     int64
	Mode     os.FileMode
	Mtime    int64
}

func snapshotHookExecutable(ctx context.Context, path string) (hookExecutable, error) {
	var result hookExecutable
	if !validPathInput(path) {
		return result, ErrAttachmentUnavailable
	}
	canonical, err := CanonicalPath(path)
	if err != nil || canonical != path {
		return result, ErrAttachmentUnavailable
	}
	before, err := os.Lstat(path)
	if err != nil || !before.Mode().IsRegular() || before.Mode().Perm()&0111 == 0 || before.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 || before.Size() < 0 || before.Size() > hookbridge.MaxExecutableBytes {
		return result, ErrAttachmentUnavailable
	}
	f, err := secureOpen(path, false)
	if err != nil {
		return result, ErrAttachmentUnavailable
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !os.SameFile(before, info) || info.Mode() != before.Mode() || info.Size() != before.Size() || !info.ModTime().Equal(before.ModTime()) {
		return result, ErrAttachmentUnavailable
	}
	h := sha256.New()
	buffer := make([]byte, 64<<10)
	var total int64
	for {
		if ctx.Err() != nil {
			return result, ErrAttachmentUnavailable
		}
		n, readErr := f.Read(buffer)
		total += int64(n)
		if total > hookbridge.MaxExecutableBytes {
			return result, ErrAttachmentUnavailable
		}
		_, _ = h.Write(buffer[:n])
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return result, ErrAttachmentUnavailable
		}
	}
	end, err := f.Stat()
	after, pathErr := os.Lstat(path)
	if err != nil || pathErr != nil || !os.SameFile(info, end) || !os.SameFile(info, after) || info.Size() != total || end.Size() != info.Size() || after.Size() != info.Size() || end.Mode() != info.Mode() || after.Mode() != info.Mode() || !end.ModTime().Equal(info.ModTime()) || !after.ModTime().Equal(info.ModTime()) {
		return result, ErrAttachmentUnavailable
	}
	id, err := secureIdentity(info)
	if err != nil {
		return result, ErrAttachmentUnavailable
	}
	return hookExecutable{path, id, hex.EncodeToString(h.Sum(nil)), total, info.Mode(), info.ModTime().UnixNano()}, nil
}

type peerCapture struct {
	buffer   bytes.Buffer
	limit    int
	overflow bool
	cancel   context.CancelFunc
	retain   bool
}

func (w *peerCapture) Write(data []byte) (int, error) {
	n := len(data)
	remaining := w.limit - w.buffer.Len()
	// The discarded stream still counts: buffer retains a bounded byte count.
	if len(data) > remaining {
		w.overflow = true
		w.cancel()
		data = data[:remaining]
	}
	if w.retain {
		_, _ = w.buffer.Write(data)
	} else {
		_, _ = w.buffer.Write(make([]byte, len(data)))
	}
	return n, nil
}

func qualifyHookExecutable(ctx context.Context, path, dir string) (hookExecutable, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	before, err := snapshotHookExecutable(ctx, path)
	if err != nil {
		return hookExecutable{}, err
	}
	env, err := mutationEnvironment()
	if err != nil {
		return hookExecutable{}, err
	}
	cmd := exec.CommandContext(ctx, path, "hook-bridge", "capabilities", "--json")
	cmd.Dir = dir
	cmd.Env = hookbridge.Scrub(env)
	cmd.Stdin = bytes.NewReader(nil)
	cmd.WaitDelay = 100 * time.Millisecond
	stdout := &peerCapture{limit: hookbridge.MaxDescriptorBytes, cancel: cancel, retain: true}
	stderr := &peerCapture{limit: hookbridge.MaxStderrBytes, cancel: cancel}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	if cmd.Run() != nil || ctx.Err() != nil || stdout.overflow || stderr.overflow {
		return hookExecutable{}, ErrAttachmentUnavailable
	}
	if _, err := hookbridge.DecodeDescriptor(stdout.buffer.Bytes()); err != nil {
		return hookExecutable{}, ErrAttachmentUnavailable
	}
	after, err := snapshotHookExecutable(ctx, path)
	if err != nil || before != after {
		return hookExecutable{}, ErrAttachmentUnavailable
	}
	return before, nil
}

// Inspect actual native configuration, not the guarded read-probe environment
// that intentionally masks core.hooksPath/global configuration.
func requireDefaultNativeHooks(ctx context.Context, repo Repository) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	env, err := mutationEnvironment()
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, "git", "--git-dir="+repo.GitDir, "--work-tree="+repo.SourceDir, "config", "--includes", "--get-all", "core.hooksPath")
	cmd.Dir = repo.SourceDir
	cmd.Env = hookbridge.Scrub(env)
	cmd.Stdin = bytes.NewReader(nil)
	cmd.WaitDelay = 100 * time.Millisecond
	stdout := &peerCapture{limit: hookbridge.MaxDescriptorBytes, cancel: cancel, retain: true}
	stderr := &peerCapture{limit: hookbridge.MaxStderrBytes, cancel: cancel}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	err = cmd.Run()
	if ctx.Err() != nil || stdout.overflow || stderr.overflow {
		return ErrAttachmentUnavailable
	}
	if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 1 {
		return ErrAttachmentUnavailable
	}
	return nil
}
