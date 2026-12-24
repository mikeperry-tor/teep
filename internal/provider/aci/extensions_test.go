package aci

import (
	"bytes"
	"regexp"
	"strings"
	"testing"
)

func TestGPUOmissionClaim(t *testing.T) {
	original := fixtureBody(t)
	// The November Venice recording has no GPU evidence.
	for _, tc := range []struct {
		claim, payload string
		ok             bool
	}{
		{"true", "", true}, {"false", "", false}, {"null", "", false}, {`"true"`, "", false}, {"0", "", false},
		{"true", `"nvidia_payload":"present",`, false}, {"false", `"nvidia_payload":"present",`, true},
	} {
		replacement := []byte(tc.payload + `"gpu_evidence_omitted":` + tc.claim)
		changed := regexp.MustCompile(`"gpu_evidence_omitted"\s*:\s*true`).ReplaceAll(original, replacement)
		raw, err := Parse(t.Context(), changed, "venice")
		if (err == nil) != tc.ok {
			t.Errorf("claim %s with payload=%t: %v", tc.claim, tc.payload != "", err)
		}
		if err == nil {
			for _, name := range raw.UnknownFields {
				if name == "gpu_evidence_omitted" {
					t.Error("unrecognized omission marker")
				}
			}
		}
	}
}

func TestSharedACIExtensions(t *testing.T) {
	for _, file := range []string{canonicalImageProvenanceFile, variantImageProvenanceFile} {
		body := readImageProvenanceVector(t, file)
		parse := ParseCanonical
		if file == variantImageProvenanceFile {
			parse = Parse
		}
		for _, tc := range []struct {
			key, pattern string
			bad          []string
		}{
			{"tee_only", `(?:true|false)`, []string{"null", "1", `"true"`}},
			{"build_output_sha256", `"[a-fA-F0-9]{64}"`, []string{"null", "true", `""`, `"00"`, `"` + strings.Repeat("z", 64) + `"`}},
		} {
			pattern := regexp.MustCompile(`"` + tc.key + `"\s*:\s*` + tc.pattern)
			for _, bad := range tc.bad {
				changed := pattern.ReplaceAll(body, []byte(`"`+tc.key+`":`+bad))
				if bytes.Equal(changed, body) {
					t.Fatal("missing extension in vector")
				}
				if raw, err := parse(t.Context(), changed, "test"); err == nil || raw != nil {
					t.Errorf("%s accepted malformed %s", file, tc.key)
				}
			}
		}
	}
}
