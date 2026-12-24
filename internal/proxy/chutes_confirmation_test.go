package proxy

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/13rac1/teep/internal/attestation"
	"github.com/13rac1/teep/internal/e2ee"
	"github.com/13rac1/teep/internal/provider/chutes"
	"github.com/13rac1/teep/internal/tlsct/testtls"
)

func TestChutesStreamRequiresAuthenticatedChunk(t *testing.T) {
	testtls.RunWithFallbackRoot(t, func(t *testing.T, authority *testtls.Authority) {
		t.Helper()
		model, err := e2ee.NewChutesSession()
		if err != nil {
			t.Fatal(err)
		}
		defer model.Zero()
		key := model.MLKEMClientPubKeyBase64()
		s, prov, _, _ := newChutesKeyMissTestServer(t, &mockAttester{}, &mockE2EEMaterialFetcher{}, key)
		prov.Encryptor = chutes.NewE2EE()
		prov.E2EEMaterialFetcher = &countingPool{key: key}
		for name, reply := range map[string]string{"eof": "", "end": "data: [DONE]\n\n", "usage": "data: {\"usage\":{\"completion_tokens\":2}}\n\n"} {
			t.Run(name, func(t *testing.T) {
				var sends atomic.Int32
				upstream := authority.NewTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					sends.Add(1)
					if r.Header.Get("X-E2e-Stream") != "true" {
						t.Error("expected encrypted stream")
					}
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = io.WriteString(w, reply)
				}))
				prov.BaseURL = upstream.URL
				prov.Preparer = chutes.NewPreparer(prov.APIKey, upstream.URL)
				body := strings.NewReader(`{"model":"chutes:model","stream":true,"messages":[{"role":"user","content":"test"}]}`)
				req := httptest.NewRequest(http.MethodPost, "https://proxy.example/v1/chat/completions", body)
				req.Header.Set("Content-Type", "application/json")
				rec := newInferenceRecorder()
				s.handleEndpoint(&chatEndpoint)(rec, req)
				if sends.Load() != 1 || rec.Body.Len() != 0 {
					t.Fatal("expected one request with no content relayed")
				}
				if _, ok := s.stats.getModelStats(prov.Name, "model").exchange.snapshot()[attestation.FactorE2EEUsable]; ok {
					t.Error("stream without authenticated content recorded an E2EE result")
				}
			})
		}
	})
}

func TestChutesConfirmationAfterRelay(t *testing.T) {
	ur := &upstreamResult{Meta: &e2ee.ChutesE2EE{}}
	if !ur.confirmedE2EE(e2ee.EndpointChat, true, e2ee.StreamStats{Chunks: 1}) {
		t.Error("authenticated chunk did not confirm encryption")
	}
	if !ur.confirmedE2EE(e2ee.EndpointChat, false, e2ee.StreamStats{}) {
		t.Error("successful buffered decryption did not confirm encryption")
	}
}
