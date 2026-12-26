//go:build unix

package gitui

import (
	"os"
	"syscall"
)

func gitUISignals() []os.Signal { return []os.Signal{os.Interrupt, syscall.SIGTERM} }
