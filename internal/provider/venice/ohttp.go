package venice

import (
	"crypto/ed25519"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"slices"

	"github.com/13rac1/teep/internal/jsonstrict"
	"github.com/13rac1/teep/internal/provider/nearparse"
)

// The auxiliary signature checks consistency only. The response supplies
// its own verification key. No OHTTP key participates in chat encryption.
type auxiliaryEvidence struct {
	OHTTP *nearparse.OHTTP `json:"ohttp_attestation"`
	Flat  *string          `json:"ohttp_key_config"`
}

func checkAuxiliary(body []byte) ([]string, error) {
	var aux auxiliaryEvidence
	// The complete dstack parser owns other top-level fields.
	_, missing, err := jsonstrict.Unmarshal(body, &aux)
	if err != nil {
		return nil, err
	}
	if aux.OHTTP == nil || slices.Contains(missing, "ohttp_key_config") {
		return nil, errors.New("venice: missing auxiliary OHTTP fields")
	}
	o := aux.OHTTP
	unknown := o.UnknownFields("venice")
	if o.SigningAlgo != "ed25519" {
		return unknown, errors.New("venice: unsupported OHTTP signing algorithm")
	}
	key, err := hex.DecodeString(o.SigningKey)
	if err != nil || len(key) != ed25519.PublicKeySize {
		return unknown, errors.New("venice: invalid OHTTP signing key")
	}
	config, err := hex.DecodeString(o.KeyConfig)
	if err != nil || len(config) == 0 {
		return unknown, errors.New("venice: invalid OHTTP configuration")
	}
	signature, err := hex.DecodeString(o.Signature)
	if err != nil || !ed25519.Verify(key, config, signature) {
		return unknown, errors.New("venice: invalid OHTTP configuration signature")
	}
	if aux.Flat != nil {
		other, err := hex.DecodeString(*aux.Flat)
		if err != nil || subtle.ConstantTimeCompare(config, other) != 1 {
			return unknown, errors.New("venice: conflicting OHTTP configurations")
		}
	}
	return unknown, nil
}
