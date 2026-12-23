package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

const interactivePTYMarker = "interactive-owned-pty-test-helper"

type interactivePTYResult struct {
	Terminal      bool
	StdinTerminal bool
	Consent       handoffInteractiveConsent
}

// Only the already-built test executable can take this branch. It calls the
// actual TTY adapter, never workflow/SDK code or a runtime product backend.
func TestInteractivePTYHelper(t *testing.T) {
	if len(os.Args) == 0 || os.Args[len(os.Args)-1] != interactivePTYMarker {
		return
	}
	// A lost controlling terminal should exercise the adapter's read failure,
	// rather than terminate this test child with the kernel's default SIGHUP.
	signal.Ignore(syscall.SIGHUP)
	r := interactivePTYResult{Terminal: handoffInteractiveTerminal(3), StdinTerminal: handoffInteractiveTerminal(os.Stdin.Fd())}
	r.Consent = handoffInteractiveTTY(handoffInteractivePrompt{
		Stage: "Owned PTY consent test", Digest: strings.Repeat("a", 64),
		Effects: "TEST METADATA ONLY: no SDK, source, worktree or network effects.",
		Review:  struct{ Scope string }{"tiny test metadata"}, AckLocal: true, AckWorkspace: true, Quiescent: true,
	})
	if err := json.NewEncoder(os.Stdout).Encode(r); err != nil {
		os.Exit(2)
	}
	os.Exit(0)
}

type interactivePTYBoundedOutput struct {
	data     bytes.Buffer
	overflow bool
}

func (b *interactivePTYBoundedOutput) Write(p []byte) (int, error) {
	n := len(p)
	remaining := (8 << 10) - b.data.Len()
	if n > remaining {
		b.overflow = true
		p = p[:remaining]
	}
	_, _ = b.data.Write(p)
	return n, nil
}

func TestInteractiveActualTTYOwnedPTY(t *testing.T) {
	for _, mode := range []string{"yes", "wrong-digest", "eof", "terminal-loss"} {
		t.Run(mode, func(t *testing.T) {
			// Only newly allocated PTYs are touched. The parent never acquires a
			// controlling terminal, changes its own terminal, or deletes dev nodes.
			fd, err := unix.Open("/dev/ptmx", unix.O_RDWR|unix.O_NOCTTY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
			if err != nil {
				t.Skipf("owned PTY unavailable: open ptmx: %v", err)
			}
			master := os.NewFile(uintptr(fd), "interactive-owned-pty-master")
			defer master.Close()
			if err := unix.IoctlSetPointerInt(fd, unix.TIOCSPTLCK, 0); err != nil {
				t.Skipf("owned PTY unlock unavailable: %v", err)
			}
			number, err := unix.IoctlGetInt(fd, unix.TIOCGPTN)
			if err != nil {
				t.Skipf("owned PTY slave metadata unavailable: %v", err)
			}
			slaveFD, err := unix.Open(fmt.Sprintf("/dev/pts/%d", number), unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
			if err != nil {
				t.Skipf("owned PTY slave unavailable: %v", err)
			}
			slave := os.NewFile(uintptr(slaveFD), "interactive-owned-pty-slave")
			defer slave.Close()
			termios, err := unix.IoctlGetTermios(slaveFD, unix.TCGETS)
			if err != nil {
				t.Skipf("owned PTY termios unavailable: %v", err)
			}
			termios.Lflag |= unix.ICANON
			termios.Lflag &^= unix.ECHO
			termios.Cc[unix.VEOF] = 4
			if err := unix.IoctlSetTermios(slaveFD, unix.TCSETS, termios); err != nil {
				t.Skipf("owned PTY termios configuration unavailable: %v", err)
			}
			executable, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, executable, "-test.run=^TestInteractivePTYHelper$", "--", interactivePTYMarker)
			cmd.WaitDelay = time.Second
			cmd.ExtraFiles = []*os.File{slave}
			cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 3}
			// stdin is a separate POSIX data pipe, NOT the controlling terminal.
			// Even a valid-looking grant here must never drive the adapter.
			cmd.Stdin = strings.NewReader("ack local-ready\nack workspace\nack quiescent\nyes " + strings.Repeat("a", 64) + "\n")
			var stdout, diagnostic interactivePTYBoundedOutput
			cmd.Stdout, cmd.Stderr = &stdout, &diagnostic
			if err := cmd.Start(); err != nil {
				if errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES) {
					t.Skipf("owned PTY session/control unavailable: %v", err)
				}
				t.Fatal(err)
			}
			var transcript strings.Builder
			var readerErr error
			done := make(chan struct{})
			waited := false
			defer func() {
				cancel()
				if !waited {
					_ = cmd.Wait()
				}
				_ = master.Close()
				<-done // Reap child and join the PTY reader before final FD cleanup.
			}()
			go func() {
				defer close(done)
				answers := []string{"ack local-ready", "ack workspace", "ack quiescent", "yes " + strings.Repeat("a", 64)}
				step := 0
				var buf [512]byte
				for {
					n, err := master.Read(buf[:])
					if n > 0 {
						if transcript.Len()+n > 8<<10 {
							readerErr = errors.New("PTY transcript exceeds 8 KiB")
							cancel()
							return
						}
						transcript.Write(buf[:n])
						normalized := strings.ReplaceAll(transcript.String(), "\r", "")
						if step < len(answers) && strings.Contains(normalized, "Reply exactly: "+answers[step]+"\n> ") {
							if mode == "terminal-loss" {
								_ = master.Close()
								return
							}
							answer := answers[step] + "\n"
							if mode == "eof" {
								answer = "\x04"
							}
							if mode == "wrong-digest" && step == len(answers)-1 {
								answer = "yes " + strings.Repeat("b", 64) + "\n"
							}
							if n, err := io.WriteString(master, answer); err != nil || n != len(answer) {
								if err == nil {
									err = io.ErrShortWrite
								}
								readerErr = err
								cancel()
								return
							}
							step++
						}
					}
					if err != nil {
						if !errors.Is(err, os.ErrClosed) && !errors.Is(err, syscall.EIO) && !errors.Is(err, io.EOF) {
							readerErr = err
						}
						return
					}
				}
			}()
			waitErr := cmd.Wait()
			waited = true
			_ = master.Close()
			<-done
			if ctx.Err() != nil || waitErr != nil || readerErr != nil {
				t.Fatalf("owned PTY child failed: context=%v wait=%v reader=%v stderr=%q transcript=%q", ctx.Err(), waitErr, readerErr, diagnostic.data.String(), transcript.String())
			}
			if stdout.overflow || diagnostic.overflow || diagnostic.data.Len() != 0 {
				t.Fatalf("unbounded/unexpected child output: %q", diagnostic.data.String())
			}
			var result interactivePTYResult
			decoder := json.NewDecoder(bytes.NewReader(stdout.data.Bytes()))
			decoder.DisallowUnknownFields()
			if err := decoder.Decode(&result); err != nil {
				t.Fatalf("stdout is not separate consent JSON: %v %q", err, stdout.data.String())
			}
			var extra any
			if err := decoder.Decode(&extra); err != io.EOF {
				t.Fatal("prompts/test-runner output leaked to stdout", stdout.data.String())
			}
			if !result.Terminal {
				t.Fatal("actual Linux terminal probe rejected owned slave")
			}
			if result.StdinTerminal {
				t.Fatal("child stdin must remain a separate non-terminal data pipe")
			}
			if result.Consent.Granted != (mode == "yes") {
				t.Fatalf("wrong consent for %s: %+v", mode, result)
			}
			if mode == "yes" && (!result.Consent.AckLocal || !result.Consent.AckWorkspace || !result.Consent.Quiescent) {
				t.Fatal("actual TTY failed separate assertions", result)
			}
			if !strings.Contains(transcript.String(), "TEST METADATA ONLY") || !strings.Contains(transcript.String(), "OWNER ASSERTION") {
				t.Fatal("TTY did not receive complete disclosure", transcript.String())
			}
			if strings.Contains(stdout.data.String(), "Reply exactly") {
				t.Fatal("TTY prompt leaked to stdout")
			}
		})
	}
}
