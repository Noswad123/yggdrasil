package worktree

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Hooks are per-owner and run under its mutex. A publication hook must have the
// same semantics as publishPrivate: Link for exclusive create, Rename for CAS.
// An ambiguous error is conservatively treated as possible publication.
type secureIOHooks struct {
	fileSync     func(*os.File) error
	dirSync      func(string) error
	publish      func(string, string, bool) error
	cleanup      func(string) error
	initializing func(Namespace)
	unlock       func(string) error
}

func digestRepositoryPath(path string) string {
	h := sha256.Sum256([]byte(path))
	return hex.EncodeToString(h[:])
}

func sameStateFile(a, b StateFile) bool {
	return a.Identity != "" && a.Identity == b.Identity && bytes.Equal(a.Data, b.Data)
}

func privateDirectory(path string) (string, error) {
	before, err := os.Lstat(path)
	if err != nil || !secureMetadata(before, true) {
		return "", ErrStateBlocked
	}
	f, err := secureOpen(path, true)
	if err != nil {
		return "", ErrStateBlocked
	}
	info, statErr := f.Stat()
	closeErr := f.Close()
	after, err := os.Lstat(path)
	if statErr != nil || closeErr != nil || err != nil || !secureMetadata(info, true) || !secureMetadata(after, true) || !os.SameFile(before, info) || !os.SameFile(info, after) {
		return "", ErrStateBlocked
	}
	return secureIdentity(info)
}

func readPrivateFile(path string, limit int64) (StateFile, error) {
	before, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return StateFile{}, ErrOperationNotFound
	}
	if err != nil || !secureMetadata(before, false) || before.Size() < 0 || before.Size() > limit {
		return StateFile{}, ErrStateBlocked
	}
	f, err := secureOpen(path, false)
	if err != nil {
		return StateFile{}, ErrStateBlocked
	}
	info, statErr := f.Stat()
	if statErr != nil || !secureMetadata(info, false) || !os.SameFile(before, info) || info.Size() != before.Size() {
		_ = f.Close()
		return StateFile{}, ErrStateBlocked
	}
	data, readErr := io.ReadAll(io.LimitReader(f, limit+1))
	end, endErr := f.Stat()
	closeErr := f.Close()
	after, pathErr := os.Lstat(path)
	if readErr != nil || endErr != nil || closeErr != nil || pathErr != nil || int64(len(data)) != info.Size() || int64(len(data)) > limit ||
		!secureMetadata(end, false) || !secureMetadata(after, false) || !os.SameFile(info, end) || !os.SameFile(info, after) || end.Size() != info.Size() || after.Size() != info.Size() || !end.ModTime().Equal(info.ModTime()) || !after.ModTime().Equal(info.ModTime()) {
		return StateFile{}, ErrStateBlocked
	}
	id, err := secureIdentity(info)
	if err != nil {
		return StateFile{}, ErrStateBlocked
	}
	return StateFile{Data: data, Identity: id}, nil
}

func syncDirectory(path string) error {
	f, err := secureOpen(path, true)
	if err != nil {
		return ErrStateBlocked
	}
	err = f.Sync()
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		return ErrStateBlocked
	}
	return nil
}

func writeExclusivePrivate(path string, data []byte) error {
	return writeExclusivePrivateWithSync(path, data, nil)
}

func writeExclusivePrivateWithSync(path string, data []byte, syncFile func(*os.File) error) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return ErrStateBlocked
	}
	info, statErr := f.Stat()
	n, writeErr := f.Write(data)
	var syncErr error
	if syncFile == nil {
		syncErr = f.Sync()
	} else {
		syncErr = syncFile(f)
	}
	closeErr := f.Close()
	if statErr != nil || writeErr != nil || n != len(data) || syncErr != nil || closeErr != nil {
		return ErrStateBlocked
	}
	file, err := readPrivateFile(path, MaxReceiptBytes)
	id, identityErr := secureIdentity(info)
	if err != nil || identityErr != nil || file.Identity != id || !bytes.Equal(file.Data, data) {
		return ErrStateBlocked
	}
	return nil
}

func readNamespaceReceipt(ns Namespace, id string) (StateFile, error) {
	return readNamespaceLeaf(ns, receiptLeaf, id)
}

type stateLeaf uint8

const (
	receiptLeaf stateLeaf = iota
	registryLeaf
	placementPreferencesLeaf
	presentationPreferencesLeaf
)

func leafSpec(kind stateLeaf, id string) (string, int64, error) {
	switch kind {
	case receiptLeaf:
		if uuidPattern.MatchString(id) {
			return id + ".json", MaxReceiptBytes, nil
		}
	case registryLeaf:
		if id == "" {
			return "checkouts.json", MaxRegistryBytes, nil
		}
	case placementPreferencesLeaf:
		if id == "" {
			return "preferences.json", maxPlacementPreferencesBytes, nil
		}
	case presentationPreferencesLeaf:
		if id == "" {
			return "ui-preferences.json", MaxUIPreferencesBytes, nil
		}
	}
	return "", 0, ErrStateBlocked
}

func leafDirectory(ns Namespace, kind stateLeaf) string {
	if kind == placementPreferencesLeaf || kind == presentationPreferencesLeaf {
		return ns.Root
	}
	return filepath.Join(ns.Root, "operations")
}

func readNamespaceRegistry(ns Namespace) (StateFile, error) {
	return readNamespaceLeaf(ns, registryLeaf, "")
}

func readNamespaceLeaf(ns Namespace, kind stateLeaf, id string) (StateFile, error) {
	name, limit, err := leafSpec(kind, id)
	if err != nil {
		return StateFile{}, ErrStateBlocked
	}
	ancestors, err := captureAncestors(ns.Root, ns.CommonDir)
	if err != nil || namespaceScope(ns) != nil {
		return StateFile{}, ErrStateBlocked
	}
	file, readErr := readPrivateFile(filepath.Join(leafDirectory(ns, kind), name), limit)
	if namespaceScope(ns) != nil || validateAncestors(ancestors) != nil {
		return StateFile{}, ErrStateBlocked
	}
	return file, readErr
}

// The receipt methods are called only while withOwner holds the mutex.
func (o *Owner) readReceiptFile(id string) (StateFile, error) {
	return o.readStateLeaf(receiptLeaf, id)
}

func (o *Owner) readRegistryFile() (StateFile, error) {
	return o.readStateLeaf(registryLeaf, "")
}

func (o *Owner) readStateLeaf(kind stateLeaf, id string) (StateFile, error) {
	if o.validate() != nil {
		o.poisoned = true
		return StateFile{}, ErrStateBlocked
	}
	file, err := readNamespaceLeaf(o.ns, kind, id)
	if o.validate() != nil {
		o.poisoned = true
		return StateFile{}, ErrStateBlocked
	}
	return file, err
}

func (o *Owner) receiptFiles() ([]StateFileInfo, error) {
	if o.validate() != nil {
		o.poisoned = true
		return nil, ErrStateBlocked
	}
	files, err := namespaceReceiptFiles(o.ns)
	if o.validate() != nil {
		o.poisoned = true
		return nil, ErrStateBlocked
	}
	return files, err
}

func namespaceReceiptFiles(ns Namespace) ([]StateFileInfo, error) {
	return namespaceReceiptFilesContext(context.Background(), ns)
}

func namespaceReceiptFilesContext(ctx context.Context, ns Namespace) ([]StateFileInfo, error) {
	return namespaceReceiptFilesUsing(ctx, ns, readPrivateFile)
}

// The reader is per-call so tests can cancel at an exact read boundary without
// global hooks or timing races. Production always uses readPrivateFile.
func namespaceReceiptFilesUsing(ctx context.Context, ns Namespace, read func(string, int64) (StateFile, error)) ([]StateFileInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ancestors, err := captureAncestors(ns.Root, ns.CommonDir)
	if err != nil || namespaceScope(ns) != nil {
		return nil, ErrStateBlocked
	}
	dir := filepath.Join(ns.Root, "operations")
	f, err := secureOpen(dir, true)
	if err != nil {
		return nil, ErrStateBlocked
	}
	info, statErr := f.Stat()
	if statErr != nil {
		_ = f.Close()
		return nil, ErrStateBlocked
	}
	id, err := secureIdentity(info)
	if err != nil || id != ns.OperationsIdentity || !secureMetadata(info, true) {
		_ = f.Close()
		return nil, ErrStateBlocked
	}
	defer f.Close()
	var entries []os.DirEntry
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		batch, readErr := f.ReadDir(32)
		entries = append(entries, batch...)
		if len(entries) > MaxReceiptRecords+1 {
			return nil, ErrCapacityExceeded
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return nil, ErrStateBlocked
		}
	}
	if err := f.Close(); err != nil {
		return nil, ErrStateBlocked
	}
	if len(entries) > MaxReceiptRecords+1 {
		return nil, ErrCapacityExceeded
	}
	result := make([]StateFileInfo, 0, len(entries))
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		name := entry.Name()
		if name == "checkouts.json" {
			file, err := readNamespaceRegistry(ns)
			if err != nil {
				return nil, ErrStateBlocked
			}
			if _, err := decodeRegistryContext(ctx, ns, file); err != nil {
				return nil, err
			}
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			continue
		}
		if !strings.HasSuffix(name, ".json") || !uuidPattern.MatchString(strings.TrimSuffix(name, ".json")) {
			return nil, ErrStateBlocked
		}
		file, err := read(filepath.Join(dir, name), MaxReceiptBytes)
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err != nil {
			return nil, ErrStateBlocked
		}
		result = append(result, StateFileInfo{Name: name, Size: int64(len(file.Data))})
		if len(result) > MaxReceiptRecords {
			return nil, ErrCapacityExceeded
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if namespaceScope(ns) != nil || validateAncestors(ancestors) != nil {
		return nil, ErrStateBlocked
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Name < result[j].Name })
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return result, nil
}

func publishPrivate(temp, target string, replace bool) error {
	if replace {
		return os.Rename(temp, target)
	}
	// Link is atomic no-replace on both supported platforms. The temporary link
	// is removed before validating the published file's single-link invariant.
	return os.Link(temp, target)
}

func (o *Owner) writeReceiptFile(id string, data []byte, expected *StateFile) (Publication, error) {
	return o.writeStateLeaf(receiptLeaf, id, data, expected)
}

func (o *Owner) writeRegistryFile(data []byte, expected *StateFile) (Publication, error) {
	return o.writeStateLeaf(registryLeaf, "", data, expected)
}

func (o *Owner) writeStateLeaf(kind stateLeaf, id string, data []byte, expected *StateFile, prepublish ...func() error) (Publication, error) {
	o.lastPublication = StateFile{}
	if o.validate() != nil {
		o.poisoned = true
		return NotPublished, ErrStateBlocked
	}
	name, limit, err := leafSpec(kind, id)
	if err != nil || int64(len(data)) > limit {
		return NotPublished, ErrStateBlocked
	}
	dir := filepath.Join(o.ns.Root, "operations")
	targetDir := leafDirectory(o.ns, kind)
	target := filepath.Join(targetDir, name)
	if expected != nil {
		actual, err := readPrivateFile(target, limit)
		if err != nil {
			if err == ErrOperationNotFound {
				return NotPublished, ErrStaleReceipt
			}
			return NotPublished, ErrStateBlocked
		}
		if !sameStateFile(actual, *expected) {
			return NotPublished, ErrStaleReceipt
		}
	}
	// Bound the directory before adding a record or temporary. CAS is allowed
	// at capacity; exclusive attempts at capacity never replace an existing file.
	files, err := o.receiptFiles()
	if err != nil {
		return NotPublished, err
	}
	if kind == receiptLeaf && expected == nil && len(files) >= MaxReceiptRecords {
		return NotPublished, ErrCapacityExceeded
	}
	tempID, err := NewOperationID()
	if err != nil {
		return NotPublished, ErrStateBlocked
	}
	temp := filepath.Join(dir, ".write-"+tempID)
	f, err := os.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return NotPublished, ErrStateBlocked
	}
	tempInfo, statErr := f.Stat()
	cleanup := func() error {
		if o.validateOwnedAncestors() != nil || namespaceScope(o.ns) != nil {
			return ErrStateBlocked
		}
		st, err := os.Lstat(temp)
		if os.IsNotExist(err) && expected != nil {
			return nil
		} // Rename consumed it; publication is still verified below.
		if err != nil || tempInfo == nil || !os.SameFile(tempInfo, st) {
			return ErrStateBlocked
		}
		if o.hooks.cleanup != nil {
			return o.hooks.cleanup(temp)
		}
		return os.Remove(temp)
	}
	dirSync := syncDirectory
	if o.hooks.dirSync != nil {
		dirSync = o.hooks.dirSync
	}
	// Explicit cleanup, rather than defer-unlock, keeps uncertain failures fenced.
	fail := func(publication Publication) (Publication, error) {
		o.poisoned = true
		_ = cleanup()
		if targetDir != dir {
			_ = dirSync(dir)
			_ = dirSync(targetDir)
		}
		return publication, ErrStateBlocked
	}
	n, writeErr := f.Write(data)
	fileSync := f.Sync
	if o.hooks.fileSync != nil {
		fileSync = func() error { return o.hooks.fileSync(f) }
	}
	syncErr := fileSync()
	closeErr := f.Close()
	if statErr != nil || writeErr != nil || n != len(data) || syncErr != nil || closeErr != nil {
		return fail(NotPublished)
	}
	staged, err := readPrivateFile(temp, limit)
	tempIdentity, identityErr := secureIdentity(tempInfo)
	if err != nil || identityErr != nil || staged.Identity != tempIdentity || !bytes.Equal(staged.Data, data) || o.validate() != nil {
		return fail(NotPublished)
	}
	for _, check := range prepublish {
		if err := check(); err != nil {
			if cleanup() != nil || dirSync(dir) != nil || o.validate() != nil {
				return fail(NotPublished)
			}
			return NotPublished, err
		}
	}
	if expected != nil {
		actual, err := readPrivateFile(target, limit)
		if err != nil || !sameStateFile(actual, *expected) {
			if cleanup() != nil || dirSync(dir) != nil {
				return fail(NotPublished)
			}
			if o.validate() != nil {
				return fail(NotPublished)
			}
			return NotPublished, ErrStaleReceipt
		}
	}
	publish := publishPrivate
	if o.hooks.publish != nil {
		publish = o.hooks.publish
	}
	if err := publish(temp, target, expected != nil); err != nil {
		if expected == nil && os.IsExist(err) {
			if cleanup() != nil || dirSync(dir) != nil || o.validate() != nil {
				return fail(NotPublished)
			}
			return NotPublished, ErrOperationConflict
		}
		return fail(PublishedUnconfirmed)
	}
	if cleanup() != nil {
		return fail(PublishedUnconfirmed)
	}
	actual, err := readPrivateFile(target, limit)
	if err != nil || !sameStateFile(actual, staged) || o.validate() != nil {
		return fail(PublishedUnconfirmed)
	}
	if dirSync(dir) != nil || o.validate() != nil {
		return fail(PublishedUnconfirmed)
	}
	if targetDir != dir && (dirSync(targetDir) != nil || o.validate() != nil) {
		return fail(PublishedUnconfirmed)
	}
	o.lastPublication = StateFile{Identity: actual.Identity, Data: append([]byte(nil), actual.Data...)}
	return PublishedSynced, nil
}
