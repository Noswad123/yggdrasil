# Build the CLI and handoff helpers

## Overview

The Makefile builds the main CLI and two explicit Linux helpers. Build/install
availability is not activation, signed/qualified release, remote authentication or
native acceptance. **Public Send and Apply remain blocked.** No examples on this page
were executed; this documentation change performs no build or installation.

## API / Interfaces

Go **1.27.0 minimum** is declared by the combined source's `go.mod`; Make is required
for these targets. Helpers build using the selected local toolchain, not an
independently qualified Go 1.26 compatibility baseline. Historical handoff evidence
predates native Git UI integration and used a Go 1.26 module baseline; actual
minimum-Go-1.26 native runtime/ABI checks were not run for those paths, and
newer-toolchain checks do not establish that evidence.

| Target/variable | Behavior |
| --- | --- |
| `make build` | Build host main CLI as `bin/ygg`. |
| `make build-all` | Build main CLI plus both Linux helpers, default `HELPER_GOARCH=amd64`. |
| `make build-helpers HELPER_GOARCH=arm64` | Build both helpers for Linux arm64, not the producer Mac. Only `amd64`/`arm64` admitted. |
| `make helper-digests` | Rebuild selected helpers and print SHA-256 using existing `sha256sum` or `shasum`; fail if neither exists. |
| `HELPER_BIN_DIR` | Defaults to `bin/helpers/linux-$(HELPER_GOARCH)`. |
| `make install-helpers HELPER_INSTALL_DIR=/absolute/path` | Rebuild and locally copy both helpers with mode `0755`; explicit absolute destination required. |

Helpers are `ygg-handoff-helper` (receive/verify) and `ygg-handoff-collect-helper`
(read-only remote capture). Builds use `GOTOOLCHAIN=local GOOS=linux`, selected
`GOARCH`, `CGO_ENABLED=0`, `-mod=readonly -trimpath -buildvcs=false`. The separate
main CLI target uses ordinary `go build`; helper cross-build settings do not apply
to it. Plain `make` remains main CLI **install**, not build-all.

## Data Flow

1. Explicitly choose the Linux destination architecture; never infer it from a Mac
   producer. Build binaries into the selected local output directory.
2. Generate digests for the **same architecture/output selection**, record helper
   version/source revision, build toolchain and artifact identity with review evidence.
3. Separately review any installation destination. `install-helpers` only creates
   that local directory/copies files: no SSH, sudo, account/config changes, remote
   deployment, activation or qualification decision. It does not create symlink
   forwarders. An absolute path is an explicit selection, not proof it is safe.
4. Configure independently established matching helper paths/digests in the separate
   [Send](../guides/handoff-send.md) and [Collect](../guides/ssh-collect.md) transport
   files only after operator review. These files are not generated or activated here.

## Edge Cases

Digests show artifact consistency/configured provenance, **not remote attestation,
remote authentication, native acceptance or permission to execute source**. Cross-
building is compile evidence only. Installing files or supplying an ACK cannot open
either fixed public gate. Exact Linux XFS/Btrfs hardware/topology, filesystem profile,
helper versions/digests and actual Mac/SSH/native behavior still require evidence
under the [completion checklist](../plans/handoff-completion.md).

`helper-digests` rebuilds before hashing; repeat `HELPER_GOARCH` and any custom output
directory consistently. No architecture, deployment path or qualified version is
guessed. The existing main install procedure remains in the [README](../../README.md).

## Example usage

Illustrative build-only commands; **not run here**:

```text
make build-all
make build-helpers HELPER_GOARCH=arm64
make helper-digests
```

The last command uses default amd64; for arm64 evidence use
`make helper-digests HELPER_GOARCH=arm64`. Installation is a separate reviewed effect,
never a prerequisite automatically performed by these examples.

## Related files

- [Makefile](../../Makefile) · [Go version and modules](../../go.mod)
- [Receive helper](../../cmd/ygg-handoff-helper) · [Collect helper](../../cmd/ygg-handoff-collect-helper)
- [Interactive composition](../guides/handoff-interactive.md) · [Destination fixtures](../plans/destination-native-qualification.md)

[Operations index](index.md) · [Documentation index](../index.md)
