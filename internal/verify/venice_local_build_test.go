package verify

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/13rac1/teep/internal/attestation"
	"github.com/13rac1/teep/internal/capture"
	"github.com/13rac1/teep/internal/config"
	"github.com/13rac1/teep/internal/jsonstrict"
	"github.com/13rac1/teep/internal/tlsct/testtls"
)

func TestVeniceLocalBuildRefusal(t *testing.T) {
	source, err := os.ReadFile("testdata/pack-small-models.yaml")
	if err != nil {
		t.Fatal(err)
	}
	testtls.RunWithFallbackRoot(t, func(t *testing.T, a *testtls.Authority) {
		t.Helper()
		for _, model := range []string{"e2ee-qwen3-6-35b-a3b", "e2ee-qwen3-8-27b"} {
			t.Run(model, func(t *testing.T) {
				data, err := os.ReadFile("../../docs/plans/venice_2026-12-24/survey/" + model + ".json")
				if err != nil {
					t.Fatal(err)
				}
				var sample struct {
					Body  json.RawMessage `json:"body"`
					Nonce string          `json:"nonce"`
					Time  time.Time       `json:"time"`
				}
				if _, _, err := jsonstrict.Unmarshal(data, &sample); err != nil {
					t.Fatal("invalid survey")
				}
				nonce, err := attestation.ParseNonce(sample.Nonce)
				if err != nil {
					t.Fatal("invalid captured challenge")
				}
				var posts atomic.Int32
				srv := a.NewTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { posts.Add(1); w.WriteHeader(http.StatusForbidden) }))
				defer srv.Close()
				routes, err := config.CompileVeniceRoutes("https://api.venice.ai", nil)
				if err != nil {
					t.Fatal(err)
				}
				route, err := routes.Resolve(model)
				if err != nil {
					t.Fatal(err)
				}
				cp := &config.Provider{Name: "venice", APIKey: "test", BaseURL: srv.URL, Routes: []config.VeniceRoute{route}, E2EE: true}
				cfg := &config.Config{Providers: map[string]*config.Provider{"venice": cp}}
				entries := []capture.RecordedEntry{
					{Method: http.MethodGet, URL: srv.URL + "/api/v1/tee/attestation?model=" + model + "&nonce=" + nonce.Hex(), Status: 200, Body: sample.Body},
					{Method: http.MethodGet, URL: "https://raw.githubusercontent.com/nearai/cvm-compose-files/e7470ad52dec670c89df19ee4f1ec1b80682d6ab/prod/pack-small-models.yaml", Status: 200, Body: source},
				}
				client := &http.Client{Transport: capture.NewReplayTransport(entries)}
				report, err := Run(t.Context(), &Options{ProviderName: "venice", Config: cfg, Provider: cp, ModelName: model, Nonce: nonce, VerificationTime: sample.Time, Client: client, MetadataClient: client})
				if err != nil {
					t.Fatalf("verify: %v", err)
				}
				if posts.Load() != 0 {
					t.Error("sent chat despite local build")
				}
				for _, f := range report.BlockedFactors() {
					if f.Name == attestation.FactorCMActions {
						if !strings.Contains(f.Detail, "model-privacy-filter") || !strings.Contains(f.Detail, "uses build") {
							t.Errorf("unexpected action failure: %s", f.Detail)
						}
						return
					}
				}
				t.Fatal("local build did not block verification")
			})
		}
	})
}
