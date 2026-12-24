package venice

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/13rac1/teep/internal/jsonstrict"
)

func TestAuxiliaryEvidence(t *testing.T) {
	body, err := os.ReadFile("../../integration/testdata/current/venice_dstack/responses/0001_api.venice.ai_api_v1_tee_attestation.body")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parseAuxiliary(body); err != nil {
		t.Fatal(err)
	}
	var parsed auxiliaryEvidence
	if _, _, err := jsonstrict.Unmarshal(body, &parsed); err != nil {
		t.Fatal(err)
	}
	nested := parsed.OHTTP
	fields := func() map[string]any {
		return map[string]any{"signing_key": nested.SigningKey, "signature": nested.Signature, "key_config": nested.KeyConfig, "signing_algo": nested.SigningAlgo}
	}
	check := func(name string, doc map[string]any, want bool) {
		t.Helper()
		data, err := json.Marshal(doc)
		if err != nil {
			t.Fatal(err)
		}
		_, err = parseAuxiliary(data)
		if (err == nil) != want {
			t.Errorf("%s: %v", name, err)
		}
	}
	extra := fields()
	extra["new_field"] = true
	wire, err := json.Marshal(map[string]any{"ohttp_attestation": extra, "ohttp_key_config": parsed.Flat})
	if err != nil {
		t.Fatal(err)
	}
	unknown, err := parseAuxiliary(wire)
	if err != nil || len(unknown) != 1 || unknown[0] != "venice.ohttp_attestation.new_field" {
		t.Fatalf("unknown fields: %v, %v", unknown, err)
	}
	check("neither", map[string]any{}, false)
	check("flat only", map[string]any{"ohttp_key_config": parsed.Flat}, false)
	check("missing flat", map[string]any{"ohttp_attestation": fields()}, false)
	check("constructed null flat", map[string]any{"ohttp_attestation": fields(), "ohttp_key_config": nil}, true)
	check("constructed null nested", map[string]any{"ohttp_attestation": nil, "ohttp_key_config": parsed.Flat}, false)
	check("conflicting copy", map[string]any{"ohttp_attestation": fields(), "ohttp_key_config": "00"}, false)
	for k := range fields() {
		for _, v := range []any{"", "zz", nil, "00", false} {
			altered := fields()
			altered[k] = v
			check(k, map[string]any{"ohttp_attestation": altered, "ohttp_key_config": nil}, false)
		}
	}
	for _, k := range []string{"signing_key", "signature", "key_config"} {
		altered := fields()
		value := []byte(altered[k].(string))
		if value[0] == '0' {
			value[0] = '1'
		} else {
			value[0] = '0'
		}
		altered[k] = string(value)
		check(k, map[string]any{"ohttp_attestation": altered, "ohttp_key_config": nil}, false)
	}
}

func parseAuxiliary(body []byte) ([]string, error) {
	var aux auxiliaryEvidence
	_, missing, err := jsonstrict.Unmarshal(body, &aux)
	if err != nil {
		return nil, err
	}
	return checkAuxiliary(&aux, missing)
}
