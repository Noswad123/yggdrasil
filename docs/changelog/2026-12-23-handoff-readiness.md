# 2026-12-23: local Start readiness and inactive filter configuration

## Scope

This source change follows the reported Mac smoke-test refusal on globally
configured Git LFS. The report established configured drivers, not whether the
repository used them. No Mac profile, Git configuration, installation or remote
workspace was changed by this implementation.

The working tree is based on `ede4e94`, following the `74eec31` handoff merge.
The unrelated documentation removal in `ede4e94` was preserved. This record does
not claim that the new source is committed, installed or natively qualified.

## Changes

- Added a separate read-only [local readiness command](../guides/handoff-readiness.md)
  for complete saved Start previews, with structured sanitized refusal details.
- Replaced configured-driver blanket refusal with whole-checkout inactive-processing
  assessment. LFS and other driver definitions do not themselves enable execution;
  active filter/encoding attributes or unsupported contexts still refuse.
- Assessed source HEAD, the entire requested base, index and working attributes
  before conversion-capable status reads. This is not limited to exported files.
- Revalidated through the existing lifecycle admission fence immediately before
  native Git starts. Replacement history/grafts and process environment/Git lookup
  drift refuse; existing durable/hook checks remain in force.
- Kept saved-preview serialization unchanged. Readiness is a separate sample,
  not LocalReady, approval, reservation, a remote probe or replay authority.

## Validation

Authoritative checks ran on Linux amd64 with Go `1.27.5`, Git `2.56.1`,
`umask 022`, `GOFLAGS=-mod=readonly`, `GOTOOLCHAIN=local`, `GOPROXY=off` and
`GOSUMDB=off`. `TMPDIR` and `GOTMPDIR` selected a private `tmp` child within a unique
disk-backed Btrfs run under `$HOME/.cache/agent-test-runs`. Existing disk-backed Go
caches were reused; no toolchain or dependencies were downloaded.

These commands passed:

```text
go build -o OWNED_RUN/bin/ygg ./cmd/ygg
YGG_TEST_BINARY=OWNED_RUN/bin/ygg go test -p=1 -count=1 -timeout=20m ./...
GORACE=atexit_sleep_ms=0 go test -race -p=1 -count=1 -timeout=5m -run '^(TestReadiness|TestLocalStartInactive|TestLocalStartFinal|TestCreateAdmission|TestNativeMutation|TestHandoffReadiness)' ./internal/handoff/start ./internal/worktree ./cmd/ygg
go vet ./...
GOOS=darwin GOARCH=arm64 CGO_ENABLED=0 go test -c -o OWNED_RUN/bin/start-darwin-arm64.test ./internal/handoff/start
GOOS=darwin GOARCH=arm64 CGO_ENABLED=0 go test -c -o OWNED_RUN/bin/worktree-darwin-arm64.test ./internal/worktree
GOOS=darwin GOARCH=arm64 CGO_ENABLED=0 go test -c -o OWNED_RUN/bin/ygg-darwin-arm64.test ./cmd/ygg
OWNED_RUN/bin/ygg handoff help
```

The uncached serial full suite exited zero in **520 seconds**. The built CLI was
selected for managed-hook integration tests. Aggregate output does not establish
individual skip counts; Darwin checks were compilation only, not execution.

Fixture coverage includes global inactive drivers through preview/readiness/local
creation/payload with zero helper executions and unchanged configuration/source
index; unselected and alternate-base conversion refusal; attribute macros and
sentinel-looking driver values; unsupported includes/worktree/info contexts;
final replacement/attribute/graft drift; HOME/XDG/PATH/lookup drift; carried-hook
compatibility; and separate read-only CLI contracts and input/output refusals.

Earlier exploratory default-parallel full-suite attempts reported failures in
untouched Collect fixtures and reached their outer or package timeout. They were
not passing regression gates, and their root cause was not established. A focused
CLI run also initially failed an outdated exact-help expectation; that assertion
was updated for the new help text before the complete passing run above. No Collect
production checks or fixture assertions were relaxed.

## Cleanup and limits

The authoritative run's temporary binaries and exact owned directory were removed
after its foreground commands finished. Exploratory agents reported their owned
run directories removed; one outer-timeout attempt did not establish child-stop
ordering before cleanup, although a later process check found no matching test
children. That limitation is not promoted to verified teardown evidence.

These are cooperative drift checks, not hostile-writer exclusion or executable
content authentication. Native Git must support `check-attr --source`; unsupported
capabilities fail closed without installing Git. The new Mac behavior, minimum Go
runtime, actual Linux destination, installed artifacts and live roundtrip remain
unqualified. Public Send and source Apply remain qualification-blocked.

[Readiness guide](../guides/handoff-readiness.md) · [Completion checklist](../plans/handoff-completion.md)

[Changelog index](index.md) · [Documentation index](../index.md)
