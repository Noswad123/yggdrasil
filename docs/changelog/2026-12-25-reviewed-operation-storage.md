# 2026-12-25: reviewed operation-storage preparation

## Source and behavior

This implementation follows the Mac report that both
`/Users/jdawson/HandoffOperations` and its `m-explore` child were missing. It is
based on `b27a548`; this record does not claim a new commit, push, installation or
native Mac run. No operator profile, Git configuration or Linux destination was
changed.

Fresh Start previews use `ygg.handoff.start-preview.v2` and bind an explicit
`root_creation_effect`: existing directory identities plus the exact ordered
private-directory creation chain. Preview and readiness remain read-only. A v2
readiness result distinguishes `existing_private` from `will_create`, sampling
physical backing and at least 2 GiB at the existing anchor.

Only separately confirmed Start can create that reviewed chain with `0700`,
held-descriptor `mkdirat`/no-follow checks, privacy validation and synchronization.
It then reproves the final root and reserves the operation through the same held
root. It does not repair permissions, adopt collisions, provision the Linux root
or replace the existing worktree/lifecycle implementation.

Legacy v1 preview bytes/digests and historical LocalReady evidence retain their
encoding. A v1 preview cannot acquire new directory-creation authority: missing
storage requires a fresh v2 review. Root preparation can precede an operation
record; known created paths and partial/unknown outcomes are reported, not rolled
back or silently retried. A crash in that interval can leave directories without
a durable operation record. See the [readiness guide](../guides/handoff-readiness.md)
and [Start contract](../architecture/handoff-start-preview.md).

## Completed validation

Authoritative checks used Linux amd64, Go `1.27.5`, Git `2.56.1`, process-local
`umask 022`, `GOFLAGS=-mod=readonly`, `GOTOOLCHAIN=local`, `GOPROXY=off` and
`GOSUMDB=off`. `TMPDIR` and `GOTMPDIR` selected a private `tmp` child inside a unique
disk-backed Btrfs run below `$HOME/.cache/agent-test-runs`; framework-managed
fixtures were cleaned by their tests. Existing disk-backed Go caches were reused.

These checks passed:

```text
go build -o OWNED_RUN/bin/ygg ./cmd/ygg
YGG_TEST_BINARY=OWNED_RUN/bin/ygg go test -p=1 -count=1 -timeout=20m ./...
GORACE=atexit_sleep_ms=0 go test -race -p=1 -count=1 -timeout=5m -run '^(TestRoot|TestOperationRoot|TestBegin|TestChildDir|TestCreatedDirectory|TestDirectoryWitness|TestPayloadDirectory|TestHandoffReadiness|TestReadiness|TestLocalStart)' ./internal/handoff/start ./internal/handoff/payload ./cmd/ygg
go vet ./...
GOOS=darwin GOARCH=arm64 CGO_ENABLED=0 go test -c -o OWNED_RUN/bin/start-darwin-arm64.test ./internal/handoff/start
GOOS=darwin GOARCH=arm64 CGO_ENABLED=0 go test -c -o OWNED_RUN/bin/payload-darwin-arm64.test ./internal/handoff/payload
GOOS=darwin GOARCH=arm64 CGO_ENABLED=0 go test -c -o OWNED_RUN/bin/ygg-darwin-arm64.test ./cmd/ygg
GOOS=darwin GOARCH=amd64 CGO_ENABLED=0 go test -c -o OWNED_RUN/bin/start-darwin-amd64.test ./internal/handoff/start
make build-helpers BIN_DIR=OWNED_RUN/bin HELPER_GOARCH=arm64
OWNED_RUN/bin/ygg handoff help
```

The uncached serial full suite exited zero in **600 seconds**. The owned built
CLI enabled managed-hook integration coverage. Aggregate output does not establish
individual skip counts. All Darwin and Linux arm64 artifacts were compile/build
evidence only, not native execution or installed qualification.

After that run, interactive help/consent text was clarified to name the reviewed
directory effects explicitly. The complete CLI package tests, CLI vet and Darwin
arm64 CLI cross-compilation passed again. A separate verbose rerun of root-walk,
root-preparation, Darwin protocol/parser and child-replacement fixtures also passed
with no skips in that selected set; those Darwin parser tests execute on Linux,
not through native libSystem.

Coverage includes exact missing-parent plans and read-only readiness, unconfirmed
and legacy no-creation refusals, existing private/unsafe storage, protected aliases,
directory identity/collision/ACL/flag refusals, mkdir/open/sync/close failures,
same-held-root reservation, child-replacement refusal before intent writes, late
root drift, latched transient publication uncertainty, and acknowledged v1/v2
historical inspection. Review findings were corrected before the final passing run.

An earlier focused run exposed outdated preview/readiness-v1 expectations; they
were updated to assert the new versioned behavior and explicit stale-plan refusal.
The first serial full run then failed `TestPayloadDirectoryIdentityRechecked`
because its temporary parent did not explicitly establish the new private-parent
precondition. The fixture now creates its owned parent as `0700`; production
checks and replacement assertions were not relaxed. The complete rerun above
passed. An exploratory agent full-suite attempt during development also failed
and timed out; it is not a completed gate. Its failed cleanup trap was followed
by exact owned-directory cleanup after test processes had stopped.

## Cleanup and remaining limits

The lead's focused and full-run foreground commands completed before their exact
owned directories and generated binaries were removed. No test/build artifacts
were intentionally retained. Shared caches and unrelated worktrees were preserved.

These are cooperative identity/privacy samples, not hostile-writer atomicity or
an executable-authentication guarantee. The Darwin privacy bridge and deny-delete
ancestor policy are source candidates with pure protocol/parser coverage and
cross-compilation, not newly executed native evidence. Native Mac runtime,
minimum-Go runtime, installed artifacts, selected Linux storage and a real
roundtrip remain unqualified. Public Send and source Apply remain blocked.

[Completion checklist](../plans/handoff-completion.md) · [Changelog index](index.md)
