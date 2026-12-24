package aci

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/13rac1/teep/internal/attestation"
	"github.com/13rac1/teep/internal/e2ee"
)

func TestCanonicalOHTTP(t *testing.T) {
	body, err := os.ReadFile("testdata/canonical_ohttp.json")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := ParseCanonical(t.Context(), body, "phalacloud")
	if err != nil {
		t.Fatal(err)
	}
	at, err := time.Parse(time.RFC3339Nano, "2026-12-25T22:38:53.563843Z")
	if err != nil {
		t.Fatal(err)
	}
	nonce, err := attestation.ParseNonce("e337b2b50dce955b0b418688af8b54b21a856d16673d7f7d8c09cc6bab730959")
	if err != nil {
		t.Fatal(err)
	}
	quote := attestation.VerifyTDXQuoteOffline(t.Context(), raw.GatewayIntelQuote, at)
	if quote.ParseErr != nil || quote.CertChainErr != nil || quote.SignatureErr != nil {
		t.Fatal("invalid gateway quote")
	}
	if _, err := (StatementReportDataVerifier{}).VerifyReportData(quote.ReportData, raw, nonce); err != nil {
		t.Fatal(err)
	}
	result := VerifyKeyset(raw, at, GatewayPins())
	if result.Err != nil || !result.CustodyChainValid || !result.KeysetDigestMatch || !result.KeysetNotExpired || raw.ACIV2Permitted || raw.ACIV21KeyID == "" {
		t.Fatalf("invalid v2.1 selection: %v", result.Err)
	}
	ks := raw.ACIWorkloadKeyset.(*aciWorkloadKeyset)
	keys := ks.E2EEPublicKeys
	if len(keys) != 4 || keys[2].Algo != e2ee.ACIv21Algo || keys[3].Algo != "ohttp-mlkem768-x25519-hkdf-sha256-aes-256-gcm" {
		t.Fatal("unexpected gateway fixture")
	}
	selected, v2, err := canonicalSuite(ks)
	if err != nil {
		t.Fatal(err)
	}
	if v2 || selected == nil || selected.KeyID != keys[2].KeyID || subtle.ConstantTimeCompare([]byte(selected.PublicKey), []byte(keys[2].PublicKey)) != 1 {
		t.Fatal("did not select the advertised v2.1 key")
	}
	current := keys[3]
	change := func(mutate func([]byte)) aciKey {
		t.Helper()
		b, err := hex.DecodeString(current.PublicKey)
		if err != nil {
			t.Fatal(err)
		}
		mutate(b)
		sum := sha256.Sum256(b[3:1219])
		b[0] = sum[0]
		return aciKey{Algo: current.Algo, KeyID: "next", PublicKey: hex.EncodeToString(b)}
	}
	next := change(func(b []byte) { b[1186] ^= 1 })
	third := change(func(b []byte) { b[1186] ^= 2 })
	third.KeyID = "third"
	rejectOHTTP(t, keys[2], current, next, third)
	rotation := aciWorkloadKeyset{E2EEPublicKeys: append([]aciKey{next}, keys...)}
	if chosen, allow, err := canonicalSuite(&rotation); err != nil || allow || chosen == nil || chosen.KeyID != selected.KeyID {
		t.Fatalf("rotation: %v", err)
	}
	for name, bad := range map[string]aciKey{
		"short":          {current.KeyID, current.Algo, current.PublicKey[2:]},
		"long":           {current.KeyID, current.Algo, current.PublicKey + "00"},
		"uppercase":      {current.KeyID, current.Algo, strings.ToUpper(current.PublicKey)},
		"encoding":       {current.KeyID, current.Algo, "zz" + current.PublicKey[2:]},
		"identifier":     {current.KeyID, current.Algo, "00" + current.PublicKey[2:]},
		"kem":            change(func(b []byte) { b[1] ^= 1 }),
		"length":         change(func(b []byte) { b[1220] ^= 1 }),
		"kdf":            change(func(b []byte) { b[1222] ^= 1 }),
		"aead":           change(func(b []byte) { b[1224] ^= 1 }),
		"invalid ML-KEM": change(func(b []byte) { b[3] = 255; b[4] = 255 }),
		"low order":      change(func(b []byte) { clear(b[1187:1219]) }),
		"empty ID":       {"", current.Algo, current.PublicKey},
		"padded ID":      {" key", current.Algo, current.PublicKey},
		"v2 ID":          {keys[0].KeyID, current.Algo, current.PublicKey},
		"v2.1 ID":        {keys[2].KeyID, current.Algo, current.PublicKey},
	} {
		t.Run(name, func(t *testing.T) { rejectOHTTP(t, keys[0], keys[1], keys[2], bad) })
	}
	rejectOHTTP(t, keys[0], current)
	rejectOHTTP(t, keys[2], current, aciKey{"another", current.Algo, current.PublicKey})
	rejectOHTTP(t, keys[2], current, aciKey{current.KeyID, next.Algo, next.PublicKey})
	rejectOHTTP(t, keys[2], current, aciKey{"other", "unknown", current.PublicKey})
}

func rejectOHTTP(t *testing.T, keys ...aciKey) {
	t.Helper()
	if selected, v2, err := canonicalSuite(&aciWorkloadKeyset{E2EEPublicKeys: keys}); err == nil || v2 || selected != nil {
		t.Fatal("invalid suite set did not fail closed")
	}
}
