package proxy

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/13rac1/teep/internal/attestation"
	"github.com/13rac1/teep/internal/config"
	"github.com/13rac1/teep/internal/tlsct/testtls"
)

func TestExploreReportCooldown(t *testing.T) {
	testtls.RunWithFallbackRoot(t, func(t *testing.T, a *testtls.Authority) {
		t.Helper()
		var calls atomic.Int32
		started, release := make(chan struct{}), make(chan struct{})
		ts := a.NewTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet || r.URL.Path != "/api/v1/tee/attestation" {
				t.Error("unexpected upstream request")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if calls.Add(1) == 1 {
				close(started)
				select {
				case <-release:
				case <-r.Context().Done():
					return
				}
				w.Header().Set("Retry-After", "45")
			} else {
				w.Header().Set("Retry-After", "52")
			}
			w.WriteHeader(http.StatusTooManyRequests)
		}))
		cp := &config.Provider{Name: "venice", BaseURL: ts.URL, APIKey: "test", E2EE: false, Routes: []config.VeniceRoute{{Model: "model", Upstream: "test/model", Format: attestation.FormatDstack, Protocol: "v1"}}}
		s, err := New(&config.Config{Offline: true, Providers: map[string]*config.Provider{cp.Name: cp}})
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		explore := func() int {
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/explore/attest", strings.NewReader(`{"model":"venice:model"}`))
			rec := httptest.NewRecorder()
			s.handleExploreAttest(rec, req)
			return rec.Code
		}
		done := make(chan int, 1)
		go func() { done <- explore() }()
		select {
		case <-started:
		case status := <-done:
			t.Fatalf("Explore ended before fetch, status %d", status)
		}
		code, confirmed := veniceStoreChat(t.Context(), s, false)
		first, ok := s.negCache.ActiveInfo(cp.Name, "model")
		close(release)
		if status := <-done; status != http.StatusBadGateway || code != http.StatusBadGateway || confirmed || !ok || first.TTL != 52*time.Second {
			t.Fatalf("Explore %d, chat %d, confirmation %v, cooldown %+v", status, code, confirmed, first)
		}
		if status := explore(); status != http.StatusServiceUnavailable || calls.Load() != 2 {
			t.Errorf("Explore during cooldown: status %d, calls %d", status, calls.Load())
		}
		current, ok := s.negCache.ActiveInfo(cp.Name, "model")
		if !ok || current.TTL != first.TTL || !current.RecordedAt.Equal(first.RecordedAt) {
			t.Fatal("overlapping failures changed an active cooldown")
		}
		if _, published := s.cache.Get(cp.Name, "model"); published {
			t.Fatal("Explore published a report")
		}
	})
}
