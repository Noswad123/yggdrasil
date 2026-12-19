package main

import (
	"context"
	"os"
)

const (
	bundleFormat = "ygg.capture.mac-qualification.v1"
	maxMetadata  = 64 << 10
	maxFile      = 32 << 20
	maxBundle    = 128 << 20
	maxOutput    = 128 << 10
)

// Filled at build time AFTER the corresponding fixture binary is hashed. These
// detect accidental suite/source substitutions, not publisher authentication.
var expectedSuiteHash string
var expectedSourceHash string
var expectedTestsCSV string

type member struct {
	Name       string `json:"name"`
	Size       int64  `json:"size"`
	SHA256     string `json:"sha256"`
	Executable bool   `json:"executable"`
}

type manifest struct {
	Format               string   `json:"format"`
	SourceDigest         string   `json:"source_digest"`
	Baseline             string   `json:"baseline"`
	Compiler             string   `json:"compiler"`
	Uncommitted          bool     `json:"uncommitted"`
	PublicCaptureEnabled bool     `json:"public_capture_enabled"`
	Tests                []string `json:"tests"`
	Files                []member `json:"files"`
}

type platformInfo struct {
	OS             string `json:"os"`
	Arch           string `json:"arch"`
	ProductVersion string `json:"product_version"`
	KernelRelease  string `json:"kernel_release"`
}

type diskInfo struct {
	Filesystem    string   `json:"filesystem"`
	Mount         string   `json:"mount"`
	PhysicalDisks []string `json:"physical_disks"`
}

type suiteResult struct {
	Exit        int      `json:"exit"`
	Passed      []string `json:"passed"`
	Skipped     []string `json:"skipped"`
	Failed      []string `json:"failed"`
	Missing     []string `json:"missing"`
	Stdout      string   `json:"stdout"`
	Stderr      string   `json:"stderr"`
	Truncated   bool     `json:"truncated"`
	Interrupted bool     `json:"interrupted"`
	Stopped     bool     `json:"stopped"`
}

type report struct {
	Format               string       `json:"format"`
	Status               string       `json:"status"`
	Error                string       `json:"error,omitempty"`
	Platform             platformInfo `json:"platform"`
	Disk                 diskInfo     `json:"disk"`
	SourceDigest         string       `json:"source_digest"`
	SuiteSHA256          string       `json:"suite_sha256"`
	PublicCaptureEnabled bool         `json:"public_capture_enabled"`
	Tests                *suiteResult `json:"tests,omitempty"`
	RunID                string       `json:"run_id,omitempty"`
	Cleanup              string       `json:"cleanup"`
}

type dependencies struct {
	platform func(context.Context) (platformInfo, error)
	disk     func(context.Context, string) (diskInfo, error)
	run      func(context.Context, string, string, []string) suiteResult
	remove   func(string, os.FileInfo) error
	// Private unit seam for simulated platforms; main always installs the real
	// socket-path check. No CLI/manifest/environment input can replace it.
	socketPath func(string) error
}
