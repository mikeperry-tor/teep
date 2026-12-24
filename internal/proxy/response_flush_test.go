package proxy

import (
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/13rac1/teep/internal/attestation"
	"github.com/13rac1/teep/internal/e2ee"
	"github.com/13rac1/teep/internal/tlsct/testtls"
)

type failedFlushWriter struct{ *inferenceRecorder }

func (w failedFlushWriter) FlushError() error { return io.ErrClosedPipe }
func (w failedFlushWriter) Flush()            { _ = w.FlushError() }

func TestResponseInterceptorPreservesFlushFailure(t *testing.T) {
	interceptor, writer := newResponseInterceptor(&statusRecorder{ResponseWriter: failedFlushWriter{newInferenceRecorder()}})
	if err := http.NewResponseController(writer).Flush(); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("flush error = %v, want closed pipe", err)
	}
	if !interceptor.headerSent {
		t.Fatal("flush did not record committed headers")
	}
}

func TestStatusRecorderPreservesFlushFailure(t *testing.T) {
	recorder := &statusRecorder{ResponseWriter: failedFlushWriter{newInferenceRecorder()}}
	if err := http.NewResponseController(recorder).Flush(); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("flush error = %v, want closed pipe", err)
	}
}

func TestAuthorizedFlushFailurePreventsSuccess(t *testing.T) {
	testtls.RunWithFallbackRoot(t, func(t *testing.T, authority *testtls.Authority) {
		t.Helper()
		private := authorizedTestKey(t)
		upstream := authority.NewTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			encap, err := hex.DecodeString(r.Header.Get("Ehbp-Encapsulated-Key"))
			if err != nil {
				t.Error(err)
				return
			}
			_ = decryptAuthorizedTestRequest(t, private, encap, io.LimitReader(r.Body, 1<<20))
			body, nonce := encryptAuthorizedTestResponse(t, private, encap, [][]byte{[]byte("data: {}\n\ndata: [DONE]\n\n")})
			w.Header().Set("Ehbp-Response-Nonce", nonce)
			_, _ = w.Write(body)
		}))
		defer upstream.Close()
		server, input, first := authorizedFailureFixture(t, upstream, private)
		input.stream = true
		out := server.handleAuthorizedEndpoint(t.Context(), &statusRecorder{ResponseWriter: failedFlushWriter{newInferenceRecorder()}}, input)
		if out.status != "upstream_failed" {
			t.Fatalf("status = %s, want upstream_failed", out.status)
		}
		current, ok := server.authorizations.acquire(input.key)
		if !ok || current.generation != first.generation {
			t.Fatal("downstream failure invalidated authorization")
		}
		for _, factor := range current.report.Factors {
			if factor.Name == attestation.FactorE2EEUsable && factor.Status == attestation.Pass {
				t.Fatal("failed flush promoted E2EE success")
			}
		}
	})
}

// Fail exactly one operation. A later successful call must not erase the failure.
type deliveryFailureWriter struct {
	*inferenceRecorder
	flushAt, flushes         int
	short, failWrite, failed bool
}

func (w *deliveryFailureWriter) FlushError() error {
	w.flushes++
	if w.flushes == w.flushAt {
		w.failed = true
		return io.ErrClosedPipe
	}
	w.inferenceRecorder.Flush()
	return nil
}
func (w *deliveryFailureWriter) Flush() { _ = w.FlushError() }
func (w *deliveryFailureWriter) Write(p []byte) (int, error) {
	if !w.failed && len(p) > 0 && (w.short || w.failWrite) {
		w.failed = true
		if w.short {
			return w.inferenceRecorder.Write(p[:len(p)-1])
		}
		return 0, io.ErrClosedPipe
	}
	return w.inferenceRecorder.Write(p)
}

func TestReportDeliveryFailure(t *testing.T) {
	testtls.RunWithFallbackRoot(t, func(t *testing.T, authority *testtls.Authority) {
		t.Helper()
		for _, tc := range []struct {
			name    string
			stream  bool
			flushAt int
			short   bool
		}{
			{"data", true, 1, false}, {"marker", true, 3, false}, {"write", true, 0, false}, {"buffered", false, 0, false}, {"short", false, 0, true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				up := &publicationUpstream{decrypt: true}
				s, prov := newPublicationTestServer(t, authority, keyAttester{newVeniceSigningKey(t)}, up)
				bindTestEvidence(s, prov)
				ms := &modelStats{}
				ar, status := s.attestAndCache(t.Context(), httptest.NewRecorder(), prov, "model", ms)
				if status != "" || !ar.E2EEActive {
					t.Fatal("missing authorization")
				}
				key := providerModelKey{prov.Name, "model"}
				pub := ar.Publication
				w := &deliveryFailureWriter{inferenceRecorder: newInferenceRecorder(), flushAt: tc.flushAt, failWrite: tc.flushAt == 0, short: tc.short}
				result := s.relayWithRetry(t.Context(), w, prov, "model", []byte(publicationTestBody), ar, ms, tc.stream, "/api/v1/chat/completions", e2ee.EndpointChat, "application/json")
				if !w.failed || result.status != "relay_failed" || !s.reportPublicationCurrent(key, pub) || len(up.modelKeys()) != 1 {
					t.Errorf("delivery failure lost or changed authorization: status %q, flush count %d", result.status, w.flushes)
				}
				if tc.flushAt == 1 && strings.Contains(w.Body.String(), "[DONE]") {
					t.Error("marker followed failed flush")
				}
			})
		}
	})
}
