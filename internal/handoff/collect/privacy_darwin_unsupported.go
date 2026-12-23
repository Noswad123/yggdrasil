//go:build darwin && !arm64

package collect

import "os"

func recoveryPrivacy(*os.File) error { return ErrRecovery }
