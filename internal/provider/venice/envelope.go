package venice

import (
	"errors"
	"slices"

	"github.com/13rac1/teep/internal/attestation"
	"github.com/13rac1/teep/internal/config"
	"github.com/13rac1/teep/internal/e2ee"
	"github.com/13rac1/teep/internal/jsonstrict"
)

// Check the outer selectors before parsing either evidence format. A marker
// preserves presence even when the corresponding JSON value is null.
type routeEnvelope struct {
	Model       string      `json:"model"`
	Upstream    string      `json:"upstream_model"`
	Algorithm   string      `json:"signing_algo"`
	Key         string      `json:"signing_public_key"`
	Quote       string      `json:"intel_quote"`
	Version     string      `json:"api_version"`
	Attestation routeMarker `json:"attestation"`
	Info        routeMarker `json:"info"`
	Manager     routeMarker `json:"compose_manager_attestation"`
	Gateway     routeMarker `json:"gateway_attestation"`
	Models      routeMarker `json:"model_attestations"`
	All         routeMarker `json:"all_attestations"`
	Format      routeMarker `json:"format"`
	Evidence    routeMarker `json:"evidence"`
	OHTTP       routeMarker `json:"ohttp_attestation"`
	OHTTPConfig routeMarker `json:"ohttp_key_config"`
}

func checkEnvelope(body []byte, route config.VeniceRoute) error {
	var e routeEnvelope
	// The selected parser collects the complete set of unknown fields.
	_, missing, err := jsonstrict.Unmarshal(body, &e)
	if err != nil {
		return err
	}
	if route.Protocol != "v1" || e.Model != route.Model || e.Upstream != route.Upstream || e.Quote == "" {
		return errors.New("venice: response does not match the configured v1 route")
	}
	if e.Gateway != absent || e.Models != absent || e.All != absent || e.Format != absent || e.Evidence != absent {
		return errors.New("venice: conflicting attestation formats")
	}
	var key e2ee.VeniceSession
	if e.Algorithm != "ecdsa" || key.SetModelKey(e.Key) != nil {
		return errors.New("venice: v1 requires an ECDSA secp256k1 key")
	}
	switch route.Format {
	case attestation.FormatDstack:
		if !slices.Contains(missing, "api_version") || e.Attestation != absent || e.Info != objectMarker {
			return errors.New("venice: expected dstack evidence")
		}
	case attestation.FormatACI1:
		if e.Version != "aci/1" || e.Attestation != objectMarker || e.Info != absent || e.Manager != absent || e.OHTTP != absent || e.OHTTPConfig != absent {
			return errors.New("venice: expected ACI/1 evidence")
		}
	default:
		return errors.New("venice: unsupported evidence format")
	}
	return nil
}

// A marker records presence and object shape only. The format parser
// decodes the original document and owns all nested fields.
type routeMarker uint8

const (
	absent routeMarker = iota
	present
	objectMarker
)

func (m *routeMarker) UnmarshalJSON(data []byte) error {
	*m = present
	if len(data) > 0 && data[0] == '{' {
		*m = objectMarker
	}
	return nil
}
