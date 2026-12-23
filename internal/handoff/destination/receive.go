package destination

import (
	"context"
	"io"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/transfer"
)

type ReceiveApproval struct {
	Confirmed               bool
	Quiescent               bool
	Root                    RootRef
	Expected                transfer.Expected
	DestinationPolicyDigest string
	StagingPolicyDigest     string
}

func SupportedPlatform() bool {
	return runtime.GOOS == "linux" && (runtime.GOARCH == "amd64" || runtime.GOARCH == "arm64")
}

func ValidRootRef(ref RootRef) bool {
	if ref.Path == "/" || !filepath.IsAbs(ref.Path) || filepath.Clean(ref.Path) != ref.Path || handoff.ValidatePaths([]string{strings.TrimPrefix(ref.Path, "/")}) != nil {
		return false
	}
	parts := strings.Split(ref.Identity, ":")
	if len(parts) != 3 {
		return false
	}
	for index, part := range parts {
		n, err := strconv.ParseUint(part, 16, 64)
		if err != nil || strconv.FormatUint(n, 16) != part || index > 0 && n == 0 {
			return false
		}
	}
	return true
}

// Validate does no I/O. The locally supplied root and confirmation are not read
// from the stream; a matching digest never substitutes for current write consent.
func (a ReceiveApproval) Validate() error {
	if !a.Confirmed || !a.Quiescent || !ValidRootRef(a.Root) || a.DestinationPolicyDigest != PolicyDigest() || a.StagingPolicyDigest != StagingPolicyDigest() {
		return ErrApproval
	}
	return a.Expected.Validate()
}

func Receive(ctx context.Context, a ReceiveApproval, in io.Reader) (StageResult, error) {
	return receivePlatform(ctx, a, in)
}
