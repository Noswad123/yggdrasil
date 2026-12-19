package worktree

import (
	"bytes"
	"os"
	"path/filepath"
)

// Serialize controlled Git with the existing managed-hook installer without
// holding a private-store lock across Git. This is coordination, not script trust.
const managedHookLockName = ".ygg-post-checkout.lock"

type gitHookFence struct {
	common, commonIdentity string
	file                   StateFile
	closed                 bool
}

func checkGitHookAvailability(repo Repository) error {
	file, err := readPrivateFile(filepath.Join(repo.CommonDir, managedHookLockName), 64)
	if err == ErrOperationNotFound {
		return nil
	}
	if err != nil || file.Identity == "" {
		return ErrStateBlocked
	}
	return ErrOperationBusy // Existence never proves a live installer.
}

func acquireGitHookFence(repo Repository) (*gitHookFence, error) {
	identity, err := PathIdentity(repo.CommonDir)
	if err != nil {
		return nil, ErrStateBlocked
	}
	id, err := NewOperationID()
	if err != nil {
		return nil, ErrStateBlocked
	}
	path := filepath.Join(repo.CommonDir, managedHookLockName)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		if os.IsExist(err) {
			busy := checkGitHookAvailability(repo)
			if busy == nil {
				busy = ErrOperationBusy
			}
			return nil, busy
		}
		return nil, ErrStateBlocked
	}
	info, statErr := f.Stat()
	data := []byte(id + "\n")
	n, writeErr := f.Write(data)
	syncErr := f.Sync()
	closeErr := f.Close()
	if statErr != nil || writeErr != nil || n != len(data) || syncErr != nil || closeErr != nil {
		return nil, ErrStateBlocked
	}
	file, err := readPrivateFile(path, 64)
	original, identityErr := secureIdentity(info)
	if err != nil || identityErr != nil || file.Identity != original || !bytes.Equal(file.Data, data) || syncDirectory(repo.CommonDir) != nil {
		return nil, ErrStateBlocked
	}
	current, err := PathIdentity(repo.CommonDir)
	if err != nil || current != identity {
		return nil, ErrStateBlocked
	}
	return &gitHookFence{common: repo.CommonDir, commonIdentity: identity, file: file}, nil
}

func (f *gitHookFence) Check() error {
	if f == nil || f.closed {
		return ErrStateBlocked
	}
	current, err := PathIdentity(f.common)
	if err != nil || current != f.commonIdentity {
		return ErrStateBlocked
	}
	path := filepath.Join(f.common, managedHookLockName)
	file, err := readPrivateFile(path, 64)
	if err != nil || !sameStateFile(file, f.file) {
		return ErrStateBlocked
	}
	return nil
}

func (f *gitHookFence) Close() error {
	if f == nil || f.closed {
		return nil
	}
	if err := f.Check(); err != nil {
		return err
	}
	path := filepath.Join(f.common, managedHookLockName)
	if os.Remove(path) != nil {
		return ErrStateBlocked
	}
	f.closed = true
	// Like healthy lifecycle unlock, deletion is not claimed crash-durable; a
	// resurrected stale management lock fails closed and is never auto-broken.
	return nil
}
