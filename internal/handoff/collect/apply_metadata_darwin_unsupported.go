//go:build darwin && !arm64

package collect

import "os"

func applyFSMetadata(*os.File, recoveryState, bool) error { return ErrApplyMetadata }
