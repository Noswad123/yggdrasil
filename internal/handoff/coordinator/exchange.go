package coordinator

import (
	"bytes"
	"context"
	"errors"
	"io"
	"sync"

	"yggdrasil/internal/handoff/helper"
	"yggdrasil/internal/handoff/payload"
)

type onceWriter struct {
	io.WriteCloser
	once sync.Once
	err  error
}

func (w *onceWriter) Close() error { w.once.Do(func() { w.err = w.WriteCloser.Close() }); return w.err }

type onceReader struct {
	io.ReadCloser
	once sync.Once
	err  error
}

func (r *onceReader) Close() error { r.once.Do(func() { r.err = r.ReadCloser.Close() }); return r.err }

type replyResult struct {
	data []byte
	eof  bool
	err  error
}
type sendResult struct {
	sendErr, closeErr error
	closed, attempted bool
}
type waitResult struct {
	exit helper.ProcessExit
	err  error
}
type exchangeResult struct {
	sender, halfClose, reply string
	data                     []byte
	eof                      bool
	exit                     helper.ProcessExit
}

func readReply(ctx context.Context, in io.Reader) replyResult {
	data := make([]byte, 0, helper.MaxResponseBytes+1)
	var buffer [4096]byte
	stalls := 0
	for {
		if err := ctx.Err(); err != nil {
			return replyResult{err: err}
		}
		limit := min(len(buffer), helper.MaxResponseBytes+1-len(data))
		n, err := in.Read(buffer[:limit])
		if ctx.Err() != nil {
			return replyResult{err: ctx.Err()}
		}
		if n < 0 || n > limit {
			return replyResult{err: ErrUnknown}
		}
		data = append(data, buffer[:n]...)
		if len(data) > helper.MaxResponseBytes {
			return replyResult{err: ErrUnknown}
		}
		if err == io.EOF {
			return replyResult{data: data, eof: true}
		}
		if err != nil {
			return replyResult{err: err}
		}
		if n == 0 {
			stalls++
			if stalls >= 100 {
				return replyResult{err: ErrUnknown}
			}
		} else {
			stalls = 0
		}
	}
}

// All workers are joined before return. Abort and close must unblock the trusted
// transport. A violating arbitrary implementation cannot be hard-interrupted by
// this library: cleanup may overrun its cooperative budget, never detach workers.
func exchangeSession(ctx, cleanup context.Context, s Session, startErr error, source *payload.Retained, grant payload.ExportApproval) (result exchangeResult, err error) {
	result = exchangeResult{sender: "not_attempted", halfClose: "not_attempted", reply: "not_attempted"}
	if s == nil {
		return result, errors.Join(ErrUnknown, startErr)
	}
	in, out := s.Input(), s.Output()
	var input *onceWriter
	var output *onceReader
	if in != nil {
		input = &onceWriter{WriteCloser: in}
	}
	if out != nil {
		output = &onceReader{ReadCloser: out}
	}
	work, stop := context.WithCancel(ctx)
	defer stop()
	sent := make(chan sendResult, 1)
	read := make(chan replyResult, 1)
	waited := make(chan waitResult, 1)
	if output != nil {
		go func() {
			reply := readReply(work, output)
			reply.err = errors.Join(reply.err, output.Close())
			read <- reply
		}()
	} else {
		read <- replyResult{err: ErrUnknown}
	}
	go func() { exit, err := s.Wait(work); waited <- waitResult{exit, err} }()
	if startErr == nil && input != nil && output != nil {
		result.sender = "incomplete"
		result.reply = "incomplete"
		go func() {
			err := source.Export(work, input, grant)
			if err != nil {
				sent <- sendResult{sendErr: err, attempted: true}
				return
			}
			closeErr := input.Close()
			sent <- sendResult{closeErr: closeErr, closed: true, attempted: true}
		}()
	} else {
		sent <- sendResult{sendErr: ErrUnknown}
		err = errors.Join(ErrUnknown, startErr)
	}
	aborted := false
	abort := func() {
		if aborted {
			return
		}
		aborted = true
		stop()
		err = errors.Join(err, s.Abort(cleanup))
		if input != nil {
			err = errors.Join(err, input.Close())
		}
		if output != nil {
			err = errors.Join(err, output.Close())
		}
	}
	if err != nil {
		abort()
	}
	doneSend, doneRead, doneWait := false, false, false
	canceled := work.Done()
	for !doneSend || !doneRead || !doneWait {
		select {
		case got := <-sent:
			doneSend = true
			sent = nil
			if got.sendErr != nil {
				if got.attempted {
					result.sender = "failed"
				}
				err = errors.Join(err, got.sendErr)
				abort()
			} else {
				result.sender = "succeeded"
			}
			if got.closed {
				if got.closeErr != nil {
					result.halfClose = "failed"
					err = errors.Join(err, got.closeErr)
					abort()
				} else {
					result.halfClose = "succeeded"
				}
			}
		case got := <-read:
			doneRead = true
			read = nil
			result.data = got.data
			result.eof = got.eof
			if got.err != nil || !got.eof {
				result.reply = "invalid"
				err = errors.Join(err, ErrUnknown, got.err)
				abort()
			} else {
				decoded, decodeErr := helper.DecodeReceiveResponse(bytes.NewReader(got.data))
				if decodeErr != nil || decoded.Disposition != "receiver_ready" {
					result.reply = "invalid"
					err = errors.Join(err, ErrUnknown)
					abort()
				} else {
					result.reply = "complete"
				}
			}
		case got := <-waited:
			doneWait = true
			waited = nil
			result.exit = got.exit
			if !result.exit.Known {
				result.exit.Code = 0
			}
			if got.err != nil || !got.exit.Known || got.exit.Code != 0 {
				err = errors.Join(err, ErrUnknown, got.err)
				abort()
			}
		case <-canceled:
			err = errors.Join(err, work.Err())
			abort()
			// Disable the ready cancellation arm while mandatory worker joins finish.
			canceled = nil
		}
	}
	if ctx.Err() != nil {
		err = errors.Join(err, ctx.Err())
	}
	if cleanup.Err() != nil {
		err = errors.Join(err, cleanup.Err())
	}
	if err != nil {
		return result, errors.Join(ErrUnknown, err)
	}
	return result, nil
}
