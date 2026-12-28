//go:build unix

package gitui

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"

	"github.com/jesseduffield/lazygit/pkg/app"
)

func TestRunnerOSSignalsCancelWithoutSkippingJoin(t *testing.T) {
	if signalName := os.Getenv("YGG_GIT_UI_SIGNAL_TEST_CHILD"); signalName != "" {
		sig := syscall.SIGINT
		if signalName == "TERM" {
			sig = syscall.SIGTERM
		}
		joined := false
		err := runWith(app.EmbeddedOptions{}, func(opts app.EmbeddedOptions) error {
			if err := syscall.Kill(os.Getpid(), sig); err != nil {
				return err
			}
			select {
			case <-opts.Context.Done():
			case <-time.After(2 * time.Second):
				return errors.New("signal context did not cancel")
			}
			// The root handler remains active while the embedded owner joins.
			if err := syscall.Kill(os.Getpid(), sig); err != nil {
				return err
			}
			joined = true
			return nil
		})
		if !joined || !errors.Is(err, context.Canceled) {
			t.Fatal("signal escaped join", joined, err)
		}
		return
	}
	for _, name := range []string{"INT", "TERM"} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestRunnerOSSignalsCancelWithoutSkippingJoin$")
			cmd.Env = append(os.Environ(), "YGG_GIT_UI_SIGNAL_TEST_CHILD="+name)
			if output, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("isolated signal test: %v %s", err, output)
			}
		})
	}
}
