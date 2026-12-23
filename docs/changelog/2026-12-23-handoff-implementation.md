# 2026-12-23: handoff implementation validation

## Source and scope

The initial validation below ran in `feature/arc-0060-remote-handoff`, based on
`6612771`, with implementation changes still uncommitted at that time. That
validation did not commit, install, release, transfer live source or run on a Mac.
The implementation was subsequently committed as `a42fc8c`; the separate merged-main
checks below record integration with main's `122cc35` UI/host-retirement checkpoint.

The implementation now includes selected profiles/machines, reviewed local Start,
Send orchestration, local-file and SSH Collect, acknowledged recovery reopening,
Apply review, private guarded Apply effects/journaling, controlling-terminal
interactive composition, and explicit helper build targets.

Public Send and Apply execution remain qualification-blocked. See the
[completion checklist](../plans/handoff-completion.md) for the remaining release gates.

## Environment and isolation

- Linux amd64, Go `1.27.5`; this is not minimum Go 1.26 runtime qualification.
- Unique mode-0700 test/build run directories on verified disk-backed Btrfs under
  `${XDG_CACHE_HOME:-$HOME/.cache}/agent-test-runs`.
- `TMPDIR` and `GOTMPDIR` pointed to each owned private run's `tmp` directory.
- Existing disk-backed Go caches were reused. `GOTOOLCHAIN=local`, `GOPROXY=off`
  and `GOSUMDB=off` prevented toolchain/dependency fetching during checks.
- Native/helper opt-in variables were unset. Source mutations used only owned
  synthetic fixtures; SSH sessions used owned test executables, not live servers.

## Completed checks

The corrected full-repository run used process-local `umask 022`:

```text
go test -p=1 -count=1 -timeout=20m ./...
```

It exited zero in 537 seconds: 24 packages passed and two had no test files.
Aggregate output does not establish individual skip counts or native execution.

An earlier run mistakenly applied `umask 077` to all fixtures and failed two
mode assertions. Both affected targets passed under `umask 022`, followed by the
complete clean run above. Production permission checks were not relaxed.

Targeted race and vet checks passed:

```text
go test -race -p=1 -count=1 -timeout=5m ./internal/handoff/collect ./internal/handoff/send ./cmd/ygg
go vet ./internal/handoff/collect ./internal/handoff/send ./cmd/ygg
GOOS=darwin GOARCH=arm64 CGO_ENABLED=0 go vet ./internal/handoff/collect ./cmd/ygg
```

Darwin arm64 Collect and main-CLI test binaries and the Intel Mac main-CLI
unsupported-path test binary cross-compiled with CGo disabled. None was executed
on a Mac. Earlier Linux arm64 helper builds and these checks are not hardware,
privacy, process-lifecycle, mutation or SSH-topology acceptance.

Explicit helper/main build and digest targets passed with output redirected into
the owned run directory:

```text
make build-all helper-digests BIN_DIR=OWNED_RUN/bin HELPER_GOARCH=amd64
make build-helpers BIN_DIR=OWNED_RUN/bin HELPER_GOARCH=arm64
```

Built Linux amd64 helper capabilities and main Apply/interactive help checks passed.
No install target was invoked. Temporary binary digests were consistency evidence,
not qualified deployment identities or authenticated publisher signatures.

## Important fixture evidence

- Private Apply effects exercise add/modify/delete/executable intent/new parents,
  global conflict refusal, preserved unrelated files/index, existing lifecycle owner
  coordination, per-operation no-replay fencing and journal/close uncertainty.
- Direct receiving parents must be owner-writable/searchable during global
  preflight; read-only traversal-only ancestors remain supported.
- Recovery reopening verifies returned bytes before effects and does not substitute
  committed Git blob sizes for actual captured checkout bytes, including CRLF conversion.
- Owned Linux PTY fixtures exercise the actual controlling-TTY adapter, separate
  acknowledgments/quiescence/digest consent, wrong replies, EOF and terminal loss.
- Connected SSH Collect fixtures require valid stream bytes **and** producer exit
  success before recovery readiness. They do not establish a live SSH topology.

## Merged-main integration validation

The merge combines `a42fc8c` with main's `122cc35` without restoring retired host
execution or replacing the standalone worktree UI. Module conflict resolution
retains the UI dependencies alongside handoff's Go 1.26 baseline and
`golang.org/x/sys v0.51.0`. Documentation indexes retain both workflows.

Before committing the merge, these checks passed on the resolved merged tree:

```text
go test -p=1 -run='^$' ./...
go build -o OWNED_RUN/bin/ygg ./cmd/ygg
YGG_TEST_BINARY=OWNED_RUN/bin/ygg go test -p=1 -count=1 -timeout=20m ./...
go vet ./...
GOOS=darwin GOARCH=arm64 CGO_ENABLED=0 go test -c -o OWNED_RUN/bin/ygg-darwin-arm64.test ./cmd/ygg
```

The full regression exited zero in 524 seconds, including the standalone UI
package. `YGG_TEST_BINARY` selected the freshly built, owned CLI for managed-hook
integration coverage. Aggregate output does not establish individual skip counts.
All checks used `GOFLAGS=-mod=readonly`, process-local `umask 022` and the disk-backed
isolation described above. Darwin remains compile-only; the feature-branch race
results above were not rerun on the merged tree. No install or push was performed.
The exact owned integration run directory and its temporary binary outputs were
cleaned after the checks completed.

Public Send and Apply qualification gates remain closed. This merge does not
qualify native Mac execution, installed artifacts or an actual remote roundtrip.

## Cleanup and nonclaims

Owned child processes were reaped before exact run-directory cleanup. All owned
validation directories, copied binaries and generated build outputs were removed;
shared Go caches and unrelated user/worktree/session data were retained.

No public native gate was enabled. Native Mac, selected Linux destination/storage,
installed artifacts, real owned roundtrips and user acceptance remain unrun. Old
Capture receipts retain their original scope and were not relabeled.

[Completion checklist](../plans/handoff-completion.md) · [Changelog index](index.md)
