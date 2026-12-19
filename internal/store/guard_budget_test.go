//go:build linux || darwin

package store

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

func TestGuardBudgetSessionAggregateIsNotReset(t *testing.T) {
	m, _ := attachmentGuardFixture(t)
	s := NewAttachmentSession(context.Background())
	defer s.Close()
	c, err := s.Capture(m.worktree, m.dataRoot)
	if err != nil {
		t.Fatal(err)
	}
	before := s.budget.nodes
	if err = s.Validate(m.worktree, m.dataRoot, c); err != nil {
		t.Fatal(err)
	}
	if s.budget.nodes <= before {
		t.Fatal("validation reset budget")
	}
	s.budget.nodes = guardNodes
	if err = s.Validate(m.worktree, m.dataRoot, c); !errors.Is(err, ErrAttachmentLimit) {
		t.Fatal("aggregate cap not enforced")
	}
	if _, err = s.Capture(m.worktree, m.dataRoot); !errors.Is(err, ErrAttachmentLimit) {
		t.Fatal("exhaustion not sticky")
	}
}

func TestGuardBudgetOversizedConfig(t *testing.T) {
	m, _ := attachmentGuardFixture(t)
	writeTest(t, filepath.Join(m.root, "config.json"), string(make([]byte, guardConfigBytes+1)))
	if _, err := CaptureAttachmentConsent(context.Background(), m.worktree, m.dataRoot); !errors.Is(err, ErrAttachmentLimit) {
		t.Fatal("config cap not enforced")
	}
}

func TestGuardBudgetDirectoryEntries(t *testing.T) {
	base := t.TempDir()
	for i := 0; i <= guardEntries; i++ {
		// Fixed-width unique names without adding a dependency or shell process.
		name := guardDigest(string(rune(i)))[:16]
		if err := os.WriteFile(filepath.Join(base, name), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	g := guardBudget{ctx: context.Background()}
	if _, err := g.entries(base); !errors.Is(err, ErrAttachmentLimit) {
		t.Fatal("directory cap not enforced")
	}
}

func TestGuardBudgetGitCancellationAndOutput(t *testing.T) {
	base := t.TempDir()
	bin := filepath.Join(base, "bin")
	if err := os.Mkdir(bin, 0700); err != nil {
		t.Fatal(err)
	}
	git := filepath.Join(bin, "git")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	// exec replaces the wrapper, so CommandContext owns the sleeping process.
	if err := os.WriteFile(git, []byte("#!/bin/sh\nexec sleep 30\n"), 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	g := guardBudget{ctx: ctx}
	if _, err := g.gitRun(base, nil, "probe"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("deadline not propagated")
	}
	if err := os.WriteFile(git, []byte("#!/bin/sh\nexec yes bounded-fixture\n"), 0700); err != nil {
		t.Fatal(err)
	}
	g = guardBudget{ctx: context.Background()}
	if _, err := g.gitRun(base, nil, "probe"); !errors.Is(err, ErrAttachmentLimit) {
		t.Fatal("output cap not propagated")
	}
	if g.output > guardProbeBytes {
		t.Fatal("output cap exceeded")
	}
	g = guardBudget{ctx: context.Background(), output: guardGitBytes - 1}
	if _, err := g.gitRun(base, nil, "probe"); !errors.Is(err, ErrAttachmentLimit) {
		t.Fatal("aggregate output cap not propagated")
	}
}

func TestGuardBudgetMappingCountAndPathLength(t *testing.T) {
	m, _ := attachmentGuardFixture(t)
	for _, oversizedPath := range []bool{false, true} {
		paths := []string{}
		if oversizedPath {
			p := make([]byte, guardPathBytes+1)
			for i := range p {
				p[i] = 'a'
			}
			paths = append(paths, string(p))
		} else {
			for i := 0; i < 129; i++ {
				paths = append(paths, "entry"+strconv.Itoa(i))
			}
		}
		b, err := json.Marshal(struct {
			Version int      `json:"version"`
			Common  string   `json:"source_common_dir"`
			Paths   []string `json:"managed_paths"`
		}{1, m.common, paths})
		if err != nil {
			t.Fatal(err)
		}
		writeTest(t, filepath.Join(m.root, "config.json"), string(b))
		if _, err = CaptureAttachmentConsent(context.Background(), m.worktree, m.dataRoot); !errors.Is(err, ErrAttachmentLimit) {
			t.Fatal("mapping bound not enforced")
		}
	}
}
