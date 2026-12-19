package store

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"

	"yggdrasil/internal/strictjson"
)

// ManagedHookBinding is a comparable metadata snapshot, not authority or evidence
// of executable capability negotiation. It never contains original hook contents.
type ManagedHookBinding struct {
	Present          bool   `json:"present"`
	Version          int    `json:"version"`
	CommonDir        string `json:"common_dir"`
	DataRoot         string `json:"data_root"`
	StoreRoot        string `json:"store_root"`
	Executable       string `json:"executable"`
	HooksIdentity    string `json:"hooks_identity"`
	HooksMode        uint32 `json:"hooks_mode"`
	ScriptIdentity   string `json:"script_identity"`
	ScriptDigest     string `json:"script_digest"`
	ManifestIdentity string `json:"manifest_identity"`
	ManifestDigest   string `json:"manifest_digest"`
	OriginalIdentity string `json:"original_identity,omitempty"`
	OriginalDigest   string `json:"original_digest,omitempty"`
	OriginalMode     uint32 `json:"original_mode,omitempty"`
}

func (s *AttachmentSession) InspectManagedHook(source, dataRoot string) (ManagedHookBinding, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, err := s.budget.manager(source, dataRoot)
	if err != nil {
		return ManagedHookBinding{}, attachmentError(err)
	}
	b, err := s.budget.inspectManaged(m)
	return b, attachmentError(err)
}

// AllowManagedHook records only an exact V2 snapshot. The coordinator must first
// qualify the pinned executable's defer capability; this method never executes it.
func (s *AttachmentSession) AllowManagedHook(source, dataRoot string, binding ManagedHookBinding) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !binding.Present || binding.Version != 2 {
		return ErrAttachmentBlocked
	}
	m, err := s.budget.manager(source, dataRoot)
	if err != nil {
		return attachmentError(err)
	}
	actual, err := s.budget.inspectManaged(m)
	if err != nil {
		return attachmentError(err)
	}
	if actual != binding || s.budget.allowManaged != nil && *s.budget.allowManaged != binding {
		return ErrAttachmentConsentChanged
	}
	s.budget.allowManaged = &binding
	return nil
}

// managedFile bounds a leaf acquisition in the hooks directory qualified by
// inspectManaged. Parent qualification is shared only within that inspection,
// never cached across calls or mutation leases. No executable bodies are read.
func (g *guardBudget) managedFile(p string, mode os.FileMode) ([]byte, os.FileInfo, error) {
	f, err := guardOpen(p)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, nil, err
	}
	if !st.Mode().IsRegular() || st.Mode() != mode || guardOwned(st, mode, true) != nil {
		return nil, nil, ErrAttachmentBlocked
	}
	if st.Size() > guardConfigBytes {
		return nil, nil, ErrAttachmentLimit
	}
	if err = g.spend(1); err != nil {
		return nil, nil, err
	}
	b, err := io.ReadAll(io.LimitReader(f, guardConfigBytes+1))
	if err != nil {
		return nil, nil, err
	}
	if len(b) > guardConfigBytes {
		return nil, nil, ErrAttachmentLimit
	}
	after, err := f.Stat()
	if err != nil {
		return nil, nil, err
	}
	path, err := g.lstat(p)
	if err != nil {
		return nil, nil, err
	}
	if !managedSameFile(st, after) || !managedSameFile(st, path) || guardOwned(after, mode, true) != nil || guardOwned(path, mode, true) != nil || int64(len(b)) != st.Size() {
		return nil, nil, ErrAttachmentConsentChanged
	}
	return b, st, nil
}

func managedSameFile(a, b os.FileInfo) bool {
	return os.SameFile(a, b) && a.Mode() == b.Mode() && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}

// inspectManaged is filesystem-only: safe under a short private-store lease.
// The caller supplies an already qualified manager; do not rediscover it here.
func (g *guardBudget) inspectManaged(m *Manager) (ManagedHookBinding, error) {
	var binding ManagedHookBinding
	p, meta, backup := m.hookPaths()
	dir := filepath.Dir(p)
	if err := g.checkPath(dir, true, false); err != nil {
		return binding, err
	}
	directory, err := g.lstat(dir)
	if os.IsNotExist(err) {
		return binding, nil
	}
	if err != nil {
		return binding, err
	}
	if !directory.IsDir() {
		return binding, ErrAttachmentBlocked
	}
	var present [2]bool
	for i, path := range []string{meta, backup} {
		_, err := g.lstat(path)
		if err != nil && !os.IsNotExist(err) {
			return binding, err
		}
		present[i] = err == nil
	}
	if !present[0] {
		if present[1] {
			return binding, ErrAttachmentBlocked
		}
		// An arbitrary ordinary hook is not ours to classify or acquire.
		return binding, nil
	}
	mb, ms, err := g.managedFile(meta, 0600)
	if err != nil {
		return binding, err
	}
	var h hookManifest
	if strictjson.Decode(mb, &h) != nil || h.Version != 1 && h.Version != 2 || h.Common != m.common || h.DataRoot != m.dataRoot || h.Store != m.root || h.Original != present[1] {
		return binding, ErrAttachmentBlocked
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(mb, &fields) != nil {
		return binding, ErrAttachmentBlocked
	}
	for _, key := range []string{"Version", "Common", "DataRoot", "Store", "Executable", "Original", "OriginalHash", "OriginalMode"} {
		if fields[key] == nil {
			return binding, ErrAttachmentBlocked
		}
	}
	if !filepath.IsAbs(h.Executable) || filepath.Clean(h.Executable) != h.Executable {
		return binding, ErrAttachmentBlocked
	}
	canonical, err := g.canonical(h.Executable)
	if err != nil {
		return binding, err
	}
	if canonical != h.Executable {
		return binding, ErrAttachmentBlocked
	}
	for _, part := range strings.Split(filepath.ToSlash(canonical), "/") {
		if strings.HasPrefix(part, "go-build") {
			return binding, ErrAttachmentBlocked
		}
	}
	if err = g.checkPath(canonical, false, false); err != nil {
		return binding, err
	}
	f, err := guardOpen(canonical)
	if err != nil {
		return binding, err
	}
	es, err := f.Stat()
	closeErr := f.Close()
	if err != nil {
		return binding, err
	}
	if closeErr != nil {
		return binding, closeErr
	}
	ep, err := g.lstat(canonical)
	if err != nil {
		return binding, err
	}
	if !es.Mode().IsRegular() || es.Mode().Perm()&0111 == 0 || es.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 || !managedSameFile(es, ep) {
		return binding, ErrAttachmentBlocked
	}
	b, ps, err := g.managedFile(p, 0755)
	if err != nil {
		return binding, err
	}
	if !bytes.Equal(b, m.hookScript(h)) {
		return binding, ErrAttachmentBlocked
	}
	binding = ManagedHookBinding{Present: true, Version: h.Version, CommonDir: m.common, DataRoot: m.dataRoot, StoreRoot: m.root, Executable: h.Executable, ScriptDigest: hookHash(b), ManifestDigest: hookHash(mb)}
	binding.HooksIdentity, err = guardIdentity(directory)
	if err != nil {
		return ManagedHookBinding{}, err
	}
	binding.HooksMode = uint32(directory.Mode())
	binding.ScriptIdentity, err = guardIdentity(ps)
	if err != nil {
		return ManagedHookBinding{}, err
	}
	binding.ManifestIdentity, err = guardIdentity(ms)
	if err != nil {
		return ManagedHookBinding{}, err
	}
	paths := []string{p, meta}
	stats := []os.FileInfo{ps, ms}
	if h.Original {
		ob, st, err := g.managedFile(backup, h.OriginalMode)
		if err != nil {
			return ManagedHookBinding{}, err
		}
		if hookHash(ob) != h.OriginalHash {
			return ManagedHookBinding{}, ErrAttachmentBlocked
		}
		binding.OriginalIdentity, err = guardIdentity(st)
		if err != nil {
			return ManagedHookBinding{}, err
		}
		binding.OriginalDigest, binding.OriginalMode = hookHash(ob), uint32(st.Mode())
		paths, stats = append(paths, backup), append(stats, st)
	} else if h.OriginalHash != "" || h.OriginalMode != 0 {
		return ManagedHookBinding{}, ErrAttachmentBlocked
	}
	// Recheck earlier observations after all acquisitions; never refresh a binding.
	if err = g.checkPath(dir, false, false); err != nil {
		return ManagedHookBinding{}, err
	}
	currentDir, err := g.lstat(dir)
	if err != nil {
		return ManagedHookBinding{}, err
	}
	if !os.SameFile(directory, currentDir) || !currentDir.IsDir() || directory.Mode() != currentDir.Mode() {
		return ManagedHookBinding{}, ErrAttachmentConsentChanged
	}
	for i, path := range paths {
		st, err := g.lstat(path)
		if err != nil {
			return ManagedHookBinding{}, err
		}
		if !managedSameFile(stats[i], st) || guardOwned(st, stats[i].Mode(), true) != nil {
			return ManagedHookBinding{}, ErrAttachmentConsentChanged
		}
	}
	if !h.Original {
		if _, err := g.lstat(backup); !os.IsNotExist(err) {
			return ManagedHookBinding{}, ErrAttachmentConsentChanged
		}
	}
	return binding, nil
}
