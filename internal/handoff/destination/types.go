// Package destination performs local destination admission and separately approved
// create-only staging. It invokes no program and grants no permission based on peer data.
// Admission is a sampled kernel-topology/resource observation, not reservation,
// hardware attestation, guaranteed writes or workspace publication.
package destination

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"

	"yggdrasil/internal/handoff"
)

var (
	ErrUnsupported = errors.New("destination platform or filesystem unsupported")
	ErrApproval    = errors.New("fresh exact destination approval and quiescence required")
	ErrUnsafe      = errors.New("destination root unavailable or unsafe")
	ErrChanged     = errors.New("destination identity or metadata changed")
	ErrBacking     = errors.New("supported direct kernel block topology not established")
	ErrResources   = errors.New("destination resource admission refused")
	ErrLimit       = errors.New("destination metadata or directory limit exceeded")
	ErrManifest    = errors.New("destination manifest invalid")
	ErrIO          = errors.New("destination metadata I/O unconfirmed")
	ErrNamespace   = errors.New("destination namespace already exists; inspect without replay")
)

// Changing any fixed topology/resource rule requires a new local policy identity.
const policy = "ygg.destination.v2;linux-amd64-arm64;statx-mnt-id;xfs-geometry5-internal-log-zero-rt-capacity;btrfs-singleton-ordinary-fsid-writable-subvolume-features037b-space4-reservation-counters;direct-pcie-nvme;private0700-safe-ancestors;root-entries128;dirs20000;objects16;bytes=2rounded+65536objects+67108864;reported-inodes=objects+max1024ceil10pct;btrfs-dynamic-no-inode-claim-metadata-envelope-system1MiB"

func PolicyDigest() string { sum := sha256.Sum256([]byte(policy)); return hex.EncodeToString(sum[:]) }

type RootRef struct {
	Path     string
	Identity string
}

// Approval is current trusted LOCAL input, never decoded from a received stream.
// ManifestDigest binds all operation/workspace/incarnation/source-policy intent.
// DestinationPolicyDigest separately binds the fixed destination policy. Equality
// cannot prove a caller's consent provenance or monitor later revocation.
type Approval struct {
	Approved                bool
	Quiescent               bool
	Root                    RootRef
	ManifestDigest          string
	DestinationPolicyDigest string
}

type rootSignature struct {
	dev, ino, mount uint64
	uid, gid, mode  uint32
}

// Inspection retains the actual opened object through local review. Single-use,
// nonconcurrent: OpenApproved consumes it on every attempt. Close unused inspections.
type Inspection struct {
	file  *os.File
	ref   RootRef
	chain []rootSignature
}

func (i *Inspection) Ref() RootRef {
	if i == nil {
		return RootRef{}
	}
	return i.ref
}
func (i *Inspection) Close() error {
	if i == nil || i.file == nil {
		return nil
	}
	file := i.file
	i.file = nil
	if file.Close() != nil {
		return ErrIO
	}
	return nil
}

type Snapshot struct {
	Root                    RootRef
	Namespace               string
	ManifestDigest          string
	DestinationPolicyDigest string
	Filesystem              string
	Profile                 string
	DataDevice              string
	NamespaceDevice         string
	Requirements            Requirements
	Capacity                Capacity
	InodeAccounting         string
	MetadataHeadroom        uint64
	SystemHeadroom          uint64
}

// Admission keeps the same reviewed descriptor. No writable path/FD is exported.
// Stage consumes it only with a separate fresh write grant, rather than reopening
// Snapshot.Root.Path and inferring lasting authority. Admission reserves nothing.
type Admission struct {
	file        *os.File
	snapshot    Snapshot
	chain       []rootSignature
	fingerprint string
}

func (a *Admission) Snapshot() Snapshot {
	if a == nil {
		return Snapshot{}
	}
	return a.snapshot
}
func (a *Admission) Close() error {
	if a == nil || a.file == nil {
		return nil
	}
	file := a.file
	a.file = nil
	if file.Close() != nil {
		return ErrIO
	}
	return nil
}

func InspectRoot(ctx context.Context, path string) (*Inspection, error) {
	return inspectPlatform(ctx, path)
}
func OpenApproved(ctx context.Context, inspection *Inspection, manifest handoff.Export, approval Approval) (*Admission, error) {
	return openPlatform(ctx, inspection, manifest, approval)
}
