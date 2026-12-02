package lightwell_content_client

import (
	"context"
	"errors"
	"io"
	"time"
)

var (
	ErrDownloadSizeLimit     = errors.New("unknown-length download size limit exceeded")
	ErrBodyInactivityTimeout = errors.New("download body inactivity timeout")
)

// downloadBody cancels blocked HTTP reads without a reader goroutine. The timer
// runs only during Read, so downstream backpressure does not consume the upstream
// inactivity allowance. Close releases the request context on every exit.
type downloadBody struct {
	io.ReadCloser
	ctx         context.Context
	cancel      context.CancelCauseFunc
	idleTimeout time.Duration
	remaining   int64 // -1 for a known length; otherwise the unknown-length allowance
}

func (b *downloadBody) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if b.remaining >= 0 && b.remaining < int64(len(p)) {
		// Probe at most one excess byte, including at the exact limit. Do not
		// turn the limit into a successful EOF or expose the excess byte.
		p = p[:b.remaining+1]
	}
	timer := time.AfterFunc(b.idleTimeout, func() { b.cancel(ErrBodyInactivityTimeout) })
	n, err := b.ReadCloser.Read(p)
	timer.Stop()
	if context.Cause(b.ctx) == ErrBodyInactivityTimeout {
		err = ErrBodyInactivityTimeout
	}
	if b.remaining >= 0 {
		if int64(n) > b.remaining {
			n = int(b.remaining)
			err = ErrDownloadSizeLimit
			b.cancel(err)
		}
		b.remaining -= int64(n)
	}
	return n, err
}

func (b *downloadBody) Close() error {
	b.cancel(nil)
	return b.ReadCloser.Close()
}
