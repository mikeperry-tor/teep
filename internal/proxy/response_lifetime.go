package proxy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/13rac1/teep/internal/e2ee"
)

// responseLifetime bounds buffered response processing and downstream writes
// by the same context that authorizes the upstream attempt.
type responseLifetime struct {
	http.ResponseWriter
	controller      *http.ResponseController
	contextErr      func() error
	err             error
	failedOperation string
	// onFirstWrite runs once, before the first body bytes are written to
	// the client; nil for none.
	onFirstWrite func()
}

// trackDelivery retains the first write or flush failure, even when the
// relay uses http.Flusher or ignores a write result. The caller owns deadlines.
func trackDelivery(ctx context.Context, w http.ResponseWriter) *responseLifetime {
	return &responseLifetime{ResponseWriter: w, controller: http.NewResponseController(w), contextErr: ctx.Err}
}

func newResponseLifetime(ctx context.Context, w http.ResponseWriter) (*responseLifetime, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	writer := trackDelivery(ctx, w)
	if deadline, ok := ctx.Deadline(); ok {
		if err := writer.controller.SetWriteDeadline(deadline); err != nil {
			return nil, err
		}
	}
	return writer, nil
}

func (w *responseLifetime) WriteHeader(status int) {
	if w.check() == nil {
		w.ResponseWriter.WriteHeader(status)
	}
}

func (w *responseLifetime) Write(body []byte) (int, error) {
	if err := w.check(); err != nil {
		return 0, err
	}
	// Mark content before the write: a client that closes while it reads
	// these bytes must find the stream marked. If the write fails, the
	// stream is still read to its end and checked.
	if len(body) > 0 && w.onFirstWrite != nil {
		w.onFirstWrite()
		w.onFirstWrite = nil
	}
	n, err := w.ResponseWriter.Write(body)
	if err == nil && n != len(body) {
		err = io.ErrShortWrite
	}
	w.err = err
	if err != nil {
		w.failedOperation = "downstream_write"
	}
	return n, w.check()
}

func (w *responseLifetime) Flush() {
	if w.check() == nil {
		w.err = w.controller.Flush()
		if w.err != nil {
			w.failedOperation = "downstream_flush"
		}
	}
}

// Preserve the flush capability of the intercepted writer.
func (w *responseLifetime) relayWriter() http.ResponseWriter {
	if _, ok := w.ResponseWriter.(http.Flusher); !ok {
		return struct{ http.ResponseWriter }{w}
	}
	return w
}

// Preserve independent authentication failures. Never classify or log
// a downstream failure by its text or underlying error identity.
func (w *responseLifetime) relayResult(relayErr error) error {
	if relayErr == nil && w.check() != nil {
		return fmt.Errorf("%w: downstream delivery failed", e2ee.ErrRelayFailed)
	}
	return relayErr
}

func (w *responseLifetime) check() error {
	if err := w.contextErr(); err != nil && !errors.Is(w.err, err) {
		if w.err == nil {
			return err
		}
		return errors.Join(w.err, err)
	}
	return w.err
}

type responseLifetimeReader struct {
	io.Reader
	check func() error
}

func (r responseLifetimeReader) Read(p []byte) (int, error) {
	if err := r.check(); err != nil {
		return 0, err
	}
	return r.Reader.Read(p)
}
