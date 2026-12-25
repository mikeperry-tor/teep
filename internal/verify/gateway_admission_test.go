package verify

import (
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/13rac1/teep/internal/attestation"
	"github.com/13rac1/teep/internal/capture"
	"github.com/13rac1/teep/internal/config"
	"github.com/13rac1/teep/internal/tlsct/testtls"
)

func TestACIGatewayProbeAdmission(t *testing.T) {
	testtls.RunWithFallbackRoot(t, func(t *testing.T, a *testtls.Authority) {
		t.Helper()
		for _, strict := range []bool{false, true} {
			m, entries, err := capture.Load("../integration/testdata/current/nanogpt_aci")
			if err != nil {
				t.Fatal(err)
			}
			nonce, err := attestation.ParseNonce(m.NonceHex)
			if err != nil {
				t.Fatal(err)
			}
			var posts atomic.Int32
			server := a.NewTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				posts.Add(1)
				if r.Method != http.MethodPost {
					t.Error("unexpected probe method")
				}
				w.WriteHeader(http.StatusForbidden)
			}))
			for i := range entries {
				entries[i].URL = strings.Replace(entries[i].URL, "https://nano-gpt.com", server.URL, 1)
			}
			cp := &config.Provider{Name: m.Provider, BaseURL: server.URL + "/api", APIKey: "test", E2EE: true}
			cfg := &config.Config{Providers: map[string]*config.Provider{cp.Name: cp}}
			if strict {
				cfg.AllowFail = slices.DeleteFunc(config.MergedAllowFail(cp.Name, attestation.FormatACI1, cfg, false), func(name string) bool { return name == attestation.FactorACIKeysetBinding })
			}
			client := &http.Client{Transport: capture.NewReplayTransport(entries)}
			report, err := Run(t.Context(), &Options{Config: cfg, Provider: cp, ProviderName: cp.Name, ModelName: m.Model, Nonce: nonce, Client: client, MetadataClient: client, VerificationTime: m.CapturedAt.Add(time.Duration(m.DurationMS) * time.Millisecond)})
			server.Close()
			if err != nil {
				t.Fatal(err)
			}
			if strict {
				if posts.Load() != 0 || !slices.ContainsFunc(report.BlockedFactors(), func(f attestation.FactorResult) bool { return f.Name == attestation.FactorACIKeysetBinding }) {
					t.Errorf("strict policy sent %d probes or missed the binding failure", posts.Load())
				}
			} else if posts.Load() != 1 || !slices.ContainsFunc(report.Factors, func(f attestation.FactorResult) bool {
				return f.Name == attestation.FactorE2EEUsable && f.Status == attestation.Fail
			}) {
				t.Errorf("default policy sent %d probes or missed the HTTP failure", posts.Load())
			}
		}
	})
}
