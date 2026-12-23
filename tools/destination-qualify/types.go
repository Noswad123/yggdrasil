package main

import (
	"context"
	"errors"
	"os"

	"yggdrasil/internal/handoff/destination"
)

const bundleFormat = "ygg.destination-qualification.v1"
const maxMetadata = 256 << 10
const maxMember = 32 << 20
const maxBundle = 64 << 20
const maxReport = 64 << 10

// Set only by the reviewed offline packager. A normal unbound build cannot
// qualify anything. No manifest field or runtime flag can replace this binding.
var expectedSourceDigest string

var fixtureIDs = []string{"admission", "receive-typescript", "stage-python", "reject-header", "reject-grant", "retain-truncated", "retain-trailing", "refuse-replay"}

type options struct {
	Root, Profile, RootIdentity, DestinationPolicy, StagingPolicy string
	Run, Quiescent                                                bool
}
type member struct {
	Name       string `json:"name"`
	Size       int64  `json:"size"`
	SHA256     string `json:"sha256"`
	Executable bool   `json:"executable"`
}
type manifest struct {
	Format             string   `json:"format"`
	SourceDigest       string   `json:"source_digest"`
	Fixtures           []string `json:"fixtures"`
	CoordinatorEnabled bool     `json:"coordinator_enabled"`
	Members            []member `json:"members"`
}
type platform struct {
	OS     string `json:"os"`
	Arch   string `json:"arch"`
	Kernel string `json:"kernel"`
	UID    uint32 `json:"uid"`
	EUID   uint32 `json:"euid"`
}
type bundleInfo struct{ SourceDigest, BinaryDigest string }
type observation struct {
	RootIdentity    string `json:"root_identity"`
	Filesystem      string `json:"filesystem"`
	Profile         string `json:"profile"`
	InodeAccounting string `json:"inode_accounting"`
}
type outcome struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Code   string `json:"code"`
}
type report struct {
	Format             string       `json:"format"`
	Status             string       `json:"status"`
	Platform           platform     `json:"platform"`
	SourceDigest       string       `json:"source_digest"`
	BinaryDigest       string       `json:"binary_digest"`
	Profile            string       `json:"selected_profile"`
	DestinationPolicy  string       `json:"destination_policy_digest"`
	StagingPolicy      string       `json:"staging_policy_digest"`
	Observation        *observation `json:"observation"`
	RunID              string       `json:"run_id"`
	Fixtures           []outcome    `json:"fixtures"`
	Cleanup            string       `json:"cleanup"`
	ErrorCode          string       `json:"error_code"`
	CoordinatorEnabled bool         `json:"coordinator_enabled"`
}

var errRefused = errors.New("destination qualification refused")
var errBundle = errors.New("destination qualification bundle invalid")
var errCleanup = errors.New("owned qualification cleanup incomplete")

type dependencies struct {
	platform  func() (platform, error)
	bundle    func(context.Context, string, string, string) (bundleInfo, error)
	preflight func(context.Context, string, string) (observation, error)
	create    func(context.Context, options) (*ownedRun, error)
	fixtures  func(context.Context, *ownedRun) ([]outcome, error)
	cleanup   func(context.Context, *ownedRun) error
}

func profileName(value string) string {
	switch value {
	case "xfs":
		return "xfs-internal-log-zero-rt-capacity/direct-pcie-nvme"
	case "btrfs":
		return "btrfs-singleton-ordinary-fsid-writable-subvolume/direct-pcie-nvme"
	}
	return ""
}
func resultCode(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, destination.ErrUnsupported):
		return "unsupported"
	case errors.Is(err, destination.ErrBacking):
		return "backing"
	case errors.Is(err, destination.ErrResources):
		return "resources"
	case errors.Is(err, destination.ErrNamespace):
		return "namespace"
	case errors.Is(err, destination.ErrChanged):
		return "changed"
	case errors.Is(err, errBundle):
		return "bundle"
	case errors.Is(err, errCleanup):
		return "cleanup"
	}
	return "refused"
}

// Run ownership is private to this developer harness, never product namespaces.
type ownedRun struct {
	Parent, Name, Path string
	profile            string
	parent, root       *os.File
	parentRef          destination.RootRef
	parentID, rootID   objectID
	allowed            map[string]pathRule
	origins            map[string]objectID
}
type objectID struct {
	Dev, Ino, Mount                      uint64
	UID, GID, Mode                       uint32
	Links                                uint64
	Size                                 int64
	MtimeSec, MtimeNS, CtimeSec, CtimeNS int64
}
type pathRule struct {
	Directory  bool
	Executable bool
}
