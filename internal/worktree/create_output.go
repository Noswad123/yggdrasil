package worktree

import (
	"context"
	"io"
	"os"
	"time"
)

const createTerminationGrace = 2 * time.Second

type mutationStream struct {
	reader, writer *os.File
	done           chan struct{}
	output         mutationOutput
	readErr        error
	forced         bool
}

func newMutationStream() (*mutationStream, error) {
	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	s := &mutationStream{reader: r, writer: w, done: make(chan struct{})}
	go func() {
		_, s.readErr = io.Copy(&s.output, s.reader)
		close(s.done)
	}()
	return s, nil
}

type mutationPipes struct{ stdout, stderr *mutationStream }

func newMutationPipes() (*mutationPipes, error) {
	out, err := newMutationStream()
	if err != nil {
		return nil, err
	}
	errout, err := newMutationStream()
	if err != nil {
		_ = out.writer.Close()
		_ = out.reader.Close()
		<-out.done
		return nil, err
	}
	return &mutationPipes{stdout: out, stderr: errout}, nil
}

func (p *mutationPipes) closeWriters() error {
	var first error
	for _, s := range []*mutationStream{p.stdout, p.stderr} {
		if s.writer != nil {
			if err := s.writer.Close(); first == nil {
				first = err
			}
			s.writer = nil
		}
	}
	return first
}

// One shared drain allowance, bounded by the original context. Cancellation
// already consumed the direct-child grace in Cmd.Wait; it gets no fresh grace
// here. EOF proves only descriptor closure, not descendant quiescence.
func (p *mutationPipes) finish(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, createTerminationGrace)
	defer cancel()
	uncertain := false
	for _, s := range []*mutationStream{p.stdout, p.stderr} {
		select {
		case <-s.done:
		default:
			select {
			case <-s.done:
			case <-ctx.Done():
				s.forced = true
				_ = s.reader.Close()
			}
		}
		<-s.done
		_ = s.reader.Close()
		uncertain = uncertain || s.forced || s.readErr != nil
	}
	return uncertain
}

func (p *mutationPipes) closeAndJoin() {
	_ = p.closeWriters()
	for _, s := range []*mutationStream{p.stdout, p.stderr} {
		_ = s.reader.Close()
		<-s.done
	}
}
