//go:build !linux && !darwin

package main

import "context"

// Dispatch refuses unsupported platforms before starting a terminal or worker.
func uiSignalContext() (context.Context, context.CancelFunc) {
	return context.WithCancel(context.Background())
}
