package lightwell_content_client

import (
	"context"
	"io"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type downloadReadFunc func([]byte) (int, error)

func (f downloadReadFunc) Read(p []byte) (int, error) { return f(p) }

func TestDownloadBodyProgressResetsInactivityTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancelCause(context.Background())
		defer cancel(nil)
		data := strings.NewReader("abcdef")
		body := &downloadBody{
			ReadCloser: io.NopCloser(downloadReadFunc(func(p []byte) (int, error) {
				time.Sleep(500 * time.Millisecond)
				return data.Read(p[:1])
			})),
			ctx: ctx, cancel: cancel, idleTimeout: time.Second, remaining: -1,
		}
		defer body.Close()
		// Exceed the allowance between reads too: downstream backpressure must
		// not cancel an otherwise healthy upstream body.
		var received strings.Builder
		for {
			var p [1]byte
			n, err := body.Read(p[:])
			received.Write(p[:n])
			if err == io.EOF {
				break
			}
			require.NoError(t, err)
			time.Sleep(2 * time.Second)
			synctest.Wait()
			require.NoError(t, ctx.Err())
		}
		assert.Equal(t, "abcdef", received.String())
	})
}
