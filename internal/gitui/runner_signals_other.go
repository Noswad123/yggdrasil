//go:build !unix

package gitui

import "os"

func gitUISignals() []os.Signal { return []os.Signal{os.Interrupt} }
