// ygg-handoff-helper verifies streams or explicitly receives a new private
// workspace under fresh local approval. It invokes no other program or SSH.
package main

import (
	"context"
	"os"
	"time"

	"yggdrasil/internal/handoff/helper"
)

func main() {
	os.Exit(guarded(helper.AttemptTimeout, func(ctx context.Context) int {
		return helper.Run(ctx, os.Args[1:], os.Stdin, os.Stdout)
	}, func() { os.Exit(124) }))
}

// The process watchdog covers blocked stdin (including terminal EOF) and stdout.
// Timeout can produce absent/truncated JSON and is never a verified acknowledgement.
// Tests inject only a private clock budget/expiry callback; production is fixed.
func guarded(budget time.Duration, run func(context.Context) int, expire func()) int {
	ctx, cancel := context.WithTimeout(context.Background(), budget)
	defer cancel()
	timer := time.AfterFunc(budget, expire)
	defer timer.Stop()
	return run(ctx)
}
