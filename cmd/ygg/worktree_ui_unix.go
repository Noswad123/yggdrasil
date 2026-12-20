//go:build linux || darwin

package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"
)

func uiSignalContext() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
}
