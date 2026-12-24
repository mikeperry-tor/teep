package provider_test

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/13rac1/teep/internal/provider"
	"github.com/13rac1/teep/internal/provider/neardirect"
	"github.com/13rac1/teep/internal/provider/phalacloud"
)

func TestPrepareInferenceDeadlinePrecedesEncryption(t *testing.T) {
	route, err := provider.NewResolvedRoute("https://cloud-api.near.ai", "")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	prov := &provider.Provider{E2EE: true, Encryptor: neardirect.NewE2EE()}
	req, _, err := provider.PrepareInference(ctx, prov, route, &provider.InferenceInput{SigningKey: "invalid"})
	if req != nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expired attempt: request=%v error=%v", req, err)
	}
}

func TestPrepareInferenceMissingMaterial(t *testing.T) {
	route, err := provider.NewResolvedRoute("https://cloud-api.near.ai", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, prov := range []*provider.Provider{{E2EE: true}, {E2EE: true, Encryptor: neardirect.NewE2EE()}} {
		req, encrypted, err := provider.PrepareInference(t.Context(), prov, route, &provider.InferenceInput{})
		if err == nil || req != nil || encrypted.Session != nil || encrypted.EHBP != nil {
			t.Fatal("missing encryption material accepted")
		}
	}
}

func TestTLSOnlyForwardedHash(t *testing.T) {
	route, err := provider.NewResolvedRoute("https://tee.redpill.ai", "")
	if err != nil {
		t.Fatal(err)
	}
	prov := &provider.Provider{ACISessions: true, Preparer: phalacloud.NewPreparer("test")}
	req, prepared, err := provider.PrepareInference(t.Context(), prov, route, &provider.InferenceInput{
		Body: []byte(`{"model":"m","messages":[]}`), ACISessionIDs: []string{strings.Repeat("ab", 32)}, Path: "/v1/chat/completions", ContentType: "application/json",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer req.Body.Close()
	want := sha256.Sum256([]byte(`{"messages":[],"model":"m"}`))
	received := provider.ReceiptRequestHash(&prepared)
	if prepared.ACIForwardedHash == nil || received == nil || subtle.ConstantTimeCompare(prepared.ACIForwardedHash[:], want[:]) != 1 || subtle.ConstantTimeCompare(received[:], want[:]) == 1 {
		t.Error("expected distinct received and forwarded bodies for the pinned request")
	}
}
