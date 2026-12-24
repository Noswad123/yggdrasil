package start

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"yggdrasil/internal/worktree"
)

func readinessFixture(t *testing.T) (worktree.Repository, string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "xdg"))
	p := startFixture(t, false)
	repo := worktree.Repository{SourceDir: p.SourceDir, GitDir: filepath.Join(p.SourceDir, ".git"), CommonDir: filepath.Join(p.SourceDir, ".git")}
	return repo, fixtureGit(t, p.SourceDir, "rev-parse", "HEAD")
}

func readinessWrite(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
}

func readinessRequireSource(t *testing.T, repo worktree.Repository, commit string) {
	t.Helper()
	_, err := readinessNative(context.Background(), repo, "commit", commit, nil)
	if err != nil {
		t.Skip("installed Git lacks required native --source probe; fail-closed behavior tested separately")
	}
}

func TestReadinessConfigTripletsOwned(t *testing.T) {
	repo, _ := readinessFixture(t)
	fixtureGit(t, repo.SourceDir, "config", "filter.private-driver.process", "secret-value")
	raw, err := readinessNative(context.Background(), repo, "config", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []byte("local\x00file:" + filepath.Join(repo.GitDir, "config") + "\x00filter.private-driver.process\x00")
	if !bytes.Contains(raw, want) || bytes.Contains(raw, []byte("secret-value")) {
		t.Fatalf("native triplet layout not recognized")
	}
	if err := readinessConfig(raw); err != nil {
		t.Fatal(err)
	}
}

func TestReadinessInactiveGlobalDrivers(t *testing.T) {
	for _, driver := range []string{"lfs", "arbitrary"} {
		t.Run(driver, func(t *testing.T) {
			repo, commit := readinessFixture(t)
			readinessRequireSource(t, repo, commit)
			marker := filepath.Join(t.TempDir(), "invoked")
			global := filepath.Join(os.Getenv("HOME"), ".gitconfig")
			config := "[filter \"" + driver + "\"]\n clean = touch " + marker + "\n smudge = touch " + marker + "\n process = touch " + marker + "\n required = true\n"
			readinessWrite(t, global, config)
			local, err := os.ReadFile(filepath.Join(repo.GitDir, "config"))
			if err != nil {
				t.Fatal(err)
			}
			if err := checkoutProcessing(context.Background(), repo, commit); err != nil {
				t.Fatalf("inactive driver: %v %+v", err, ReadinessIssues(err))
			}
			if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("helper executed")
			}
			got, _ := os.ReadFile(global)
			if string(got) != config {
				t.Fatal("global config changed")
			}
			got, _ = os.ReadFile(filepath.Join(repo.GitDir, "config"))
			if !bytes.Equal(got, local) {
				t.Fatal("local config changed")
			}
		})
	}
}

func TestReadinessAttributeViews(t *testing.T) {
	for _, view := range []string{"working", "cached", "commit", "HEAD", "global", "macro"} {
		for _, attr := range []string{"filter=lfs", "filter=unset", "filter=unspecified", "-filter", "filter", "working-tree-encoding=UTF-16"} {
			t.Run(view+"/"+attr, func(t *testing.T) {
				repo, base := readinessFixture(t)
				readinessRequireSource(t, repo, base)
				path := filepath.Join(repo.SourceDir, ".gitattributes")
				text := "src/main.ts " + attr + "\n"
				if view == "global" {
					path = filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "git", "attributes")
					if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
						t.Fatal(err)
					}
				}
				if view == "macro" {
					text = "[attr]convert " + attr + "\nsrc/main.ts convert\n"
				}
				readinessWrite(t, path, text)
				commit := base
				switch view {
				case "cached":
					fixtureGit(t, repo.SourceDir, "add", ".gitattributes")
					readinessWrite(t, path, "")
				case "commit", "HEAD":
					// Commit only metadata: conversion helpers must never be needed.
					fixtureGit(t, repo.SourceDir, "add", ".gitattributes")
					fixtureGit(t, repo.SourceDir, "commit", "-m", "conversion policy")
					if view == "commit" {
						commit = fixtureGit(t, repo.SourceDir, "rev-parse", "HEAD")
						fixtureGit(t, repo.SourceDir, "reset", "--hard", base)
					}
				}
				err := checkoutProcessing(context.Background(), repo, commit)
				if !errors.Is(err, ErrFilters) {
					t.Fatalf("conversion accepted: %v %+v", err, ReadinessIssues(err))
				}
			})
		}
	}
}

func TestReadinessUnsupportedContext(t *testing.T) {
	for _, key := range []string{"core.hooksPath", "core.fsmonitor", "core.attributesFile", "core.alternateRefsCommand", "include.path", "includeIf.secret-condition.path", "submodule.recurse", "extensions.worktreeConfig"} {
		t.Run(key, func(t *testing.T) {
			repo, commit := readinessFixture(t)
			fixtureGit(t, repo.SourceDir, "config", key, "")
			err := checkoutProcessing(context.Background(), repo, commit)
			if !errors.Is(err, ErrHelpers) {
				t.Fatalf("unsupported context accepted: %v", err)
			}
			encoded, _ := json.Marshal(ReadinessIssues(err))
			if strings.Contains(string(encoded), "secret-condition") || strings.Contains(err.Error(), key) {
				t.Fatal("private diagnostics")
			}
		})
	}
	for _, symlink := range []bool{false, true} {
		t.Run(map[bool]string{false: "info", true: "info-symlink"}[symlink], func(t *testing.T) {
			repo, commit := readinessFixture(t)
			path := filepath.Join(repo.CommonDir, "info", "attributes")
			if symlink {
				if err := os.Symlink("missing", path); err != nil {
					t.Fatal(err)
				}
			} else {
				readinessWrite(t, path, "")
			}
			if err := checkoutProcessing(context.Background(), repo, commit); !errors.Is(err, ErrHelpers) {
				t.Fatalf("info attrs accepted: %v", err)
			}
		})
	}
}

func TestReadinessParsersClosed(t *testing.T) {
	oid := strings.Repeat("a", 40)
	for _, raw := range []string{"x", "local\x00file:config\x00", "bogus\x00file:config\x00core.filemode\x00", "local\x00command line:\x00core.filemode\x00"} {
		if readinessConfig([]byte(raw)) == nil {
			t.Fatal("bad config accepted")
		}
	}
	for _, raw := range []string{"x", "100644 " + oid + " 1\tx\x00", "160000 " + oid + " 0\tx\x00", "100644 " + oid + " 0\t../x\x00", "100644 " + oid + " 0\tx\x00\x00"} {
		if _, err := readinessInventory([]byte(raw), false); err == nil {
			t.Fatal("bad index accepted")
		}
	}
	for _, raw := range []string{"x", "other\x00text\x00set\x00", "x\x00text\x00set\x00x\x00text\x00set\x00", "x\x00\x00set\x00"} {
		if readinessAttributes([]byte(raw), []string{"x"}, "test") == nil {
			t.Fatal("bad attributes accepted")
		}
	}
	for _, value := range []string{"unset", "unspecified", "set", "private-driver"} {
		err := readinessAttributes([]byte("x\x00filter\x00"+value+"\x00"), []string{"x"}, "test")
		if !errors.Is(err, ErrFilters) {
			t.Fatal("sentinel accepted")
		}
		data, _ := json.Marshal(ReadinessIssues(err))
		if strings.Contains(string(data), value) {
			t.Fatal("attribute value leaked")
		}
		issues := ReadinessIssues(err)
		issues[0].Reason = "changed"
		if ReadinessIssues(err)[0].Reason == "changed" {
			t.Fatal("issue storage escaped")
		}
	}
	if err := readinessAttributes([]byte("x\x00text\x00set\x00"), []string{"x"}, "test"); err != nil {
		t.Fatal(err)
	}
}

func TestReadinessProbeFailureClosed(t *testing.T) {
	repo, commit := readinessFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := checkoutProcessing(ctx, repo, commit); !errors.Is(err, ErrHelpers) {
		t.Fatalf("canceled: %v", err)
	}
	if _, err := readinessNative(context.Background(), repo, "commit", "invalid", nil); !errors.Is(err, ErrHelpers) {
		t.Fatal("invalid source accepted")
	}
	_, err := readinessNative(context.Background(), repo, "commit", commit, nil)
	if err != nil && !errors.Is(err, ErrHelpers) {
		t.Fatal("unsupported source not typed")
	}
}

func TestReadinessUnselectedTreeAndRemovedIndexPath(t *testing.T) {
	repo, base := readinessFixture(t)
	readinessRequireSource(t, repo, base)
	// This file is outside the profile's selected payload, and later outside
	// both the current index and HEAD. Only the requested whole tree sees it.
	readinessWrite(t, filepath.Join(repo.SourceDir, "unselected"), "data\n")
	fixtureGit(t, repo.SourceDir, "add", "unselected")
	fixtureGit(t, repo.SourceDir, "commit", "-m", "unselected inventory")
	readinessWrite(t, filepath.Join(repo.SourceDir, ".gitattributes"), "unselected filter=private-driver\n")
	fixtureGit(t, repo.SourceDir, "add", ".gitattributes")
	fixtureGit(t, repo.SourceDir, "commit", "-m", "unselected policy")
	commit := fixtureGit(t, repo.SourceDir, "rev-parse", "HEAD")
	fixtureGit(t, repo.SourceDir, "reset", "--hard", base)
	err := checkoutProcessing(context.Background(), repo, commit)
	if !errors.Is(err, ErrFilters) {
		t.Fatalf("unselected source policy accepted: %v", err)
	}
	issues := ReadinessIssues(err)
	if len(issues) != 1 || issues[0].View != "commit" || issues[0].Path != "unselected" {
		t.Fatalf("wrong evidence: %+v", issues)
	}
}

func TestReadinessProbeStderrSecrecy(t *testing.T) {
	repo, commit := readinessFixture(t)
	bin := t.TempDir()
	// A deliberately unsupported Git probe, not a configured conversion helper.
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\nprintf 'private-stderr-value' >&2\nexit 129\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	_, err := readinessNative(context.Background(), repo, "commit", commit, nil)
	if !errors.Is(err, ErrHelpers) {
		t.Fatalf("unsupported probe accepted: %v", err)
	}
	data, _ := json.Marshal(ReadinessIssues(err))
	if strings.Contains(err.Error()+string(data), "private-stderr-value") {
		t.Fatal("stderr escaped")
	}
}
