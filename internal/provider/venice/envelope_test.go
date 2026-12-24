package venice

import (
	"bytes"
	"os"
	"testing"

	"github.com/13rac1/teep/internal/attestation"
	"github.com/13rac1/teep/internal/config"
)

func TestRouteEnvelope(t *testing.T) {
	for _, tc := range []struct {
		name  string
		route config.VeniceRoute
	}{
		{"venice_dstack", config.VeniceRoute{Model: "e2ee-qwen3-8-27b", Upstream: "Qwen/Qwen3.8-27B", Protocol: "v1", Format: attestation.FormatDstack}},
		{"venice_aci", config.VeniceRoute{Model: "e2ee-gpt-oss-120b-p", Upstream: "openai/gpt-oss-120b", Protocol: "v1", Format: attestation.FormatACI1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, err := os.ReadFile("../../integration/testdata/current/" + tc.name + "/responses/0001_api.venice.ai_api_v1_tee_attestation.body")
			if err != nil {
				t.Fatal(err)
			}
			body = bytes.TrimSpace(body)
			if err := checkEnvelope(body, tc.route); err != nil {
				t.Fatal(err)
			}
			other := tc.route
			other.Format = attestation.FormatACI1
			if tc.route.Format == other.Format {
				other.Format = attestation.FormatDstack
			}
			if checkEnvelope(body, other) == nil {
				t.Error("accepted substituted format")
			}
			other = tc.route
			other.Upstream += "other"
			if checkEnvelope(body, other) == nil {
				t.Error("accepted conflicting upstream")
			}
			for _, field := range []string{"gateway_attestation", "model_attestations", "all_attestations", "api_version", "format", "evidence"} {
				for _, value := range []string{"null", "[]", "{}", "\"\"", "\"other\""} {
					altered := append([]byte(`{"`+field+`":`+value+","), body[1:]...)
					if checkEnvelope(altered, tc.route) == nil {
						t.Errorf("accepted %s with %s", field, value)
					}
				}
			}
			altered := bytes.Replace(body, []byte(`"ecdsa"`), []byte(`"ed25519"`), 1)
			if checkEnvelope(altered, tc.route) == nil {
				t.Error("accepted wrong signing algorithm")
			}
		})
	}
}
