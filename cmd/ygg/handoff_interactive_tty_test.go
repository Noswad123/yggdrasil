//go:build linux || darwin

package main

import (
	"os"
	"testing"
)

func TestInteractiveTerminalRefusesNonTerminalCharacterDevice(t *testing.T) {
	f, err := os.Open("/dev/null")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || info.Mode()&os.ModeCharDevice == 0 {
		t.Fatal("expected character device", err)
	}
	if handoffInteractiveTerminal(f.Fd()) {
		t.Fatal("non-terminal character device accepted")
	}
	// The helper borrows the descriptor; only the owner closes it.
	if _, err := f.Stat(); err != nil {
		t.Fatal("terminal probe closed borrowed descriptor", err)
	}
}
