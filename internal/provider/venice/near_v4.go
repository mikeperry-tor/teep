package venice

import (
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/13rac1/teep/internal/attestation"
	"github.com/13rac1/teep/internal/config"
	"github.com/13rac1/teep/internal/e2ee"
	"github.com/13rac1/teep/internal/jsonstrict"
	"github.com/13rac1/teep/internal/provider/nearparse"
)

// V4Upstream selects sealed chat only for a configured relay route.
func (a *Attester) V4Upstream(model string) string {
	r, err := a.routes.Resolve(model)
	if err != nil || r.Protocol != "near-v4" {
		return ""
	}
	return r.Upstream
}

type relayEnvelope struct {
	nearparse.RelayEvidence
	Model     string       `json:"model"`
	Upstream  string       `json:"upstream_model"`
	Protocol  string       `json:"protocol"`
	Provider  string       `json:"tee_provider"`
	Hardware  string       `json:"tee_hardware"`
	Nonce     string       `json:"nonce"`
	Source    string       `json:"nonce_source"`
	Available int          `json:"candidates_available"`
	Evaluated int          `json:"candidates_evaluated"`
	Verified  int          `json:"candidates_verified"`
	Reports   relayBatch   `json:"model_attestations"`
	Gateway   relayGateway `json:"gateway_attestation"`
	Reasoning string       `json:"reasoning_parameter,omitempty"`

	Server    *relayMetadata `json:"server_verification,omitempty"`
	Assertion bool           `json:"verified,omitempty"`
}

type relayGateway struct {
	Nonce   string                    `json:"request_nonce"`
	Address string                    `json:"signing_address"`
	Algo    string                    `json:"signing_algo"`
	Quote   string                    `json:"intel_quote"`
	Data    string                    `json:"report_data"`
	Info    nearparse.DecodedInfo     `json:"info"`
	Events  nearparse.EncodedEventLog `json:"event_log"`
}

func (g *relayGateway) UnmarshalJSON(data []byte) error {
	type wire relayGateway
	fields, err := nearparse.Object(data, (*wire)(g), "gateway_attestation")
	if err != nil {
		return err
	}
	if len(fields) != 0 {
		return errors.New("venice: unexpected sealed gateway fields")
	}
	return nil
}

type relayBatch struct {
	models []nearparse.RelayEvidence
	first  []byte
}

func (b *relayBatch) UnmarshalJSON(data []byte) error {
	var reports struct {
		Value []json.RawMessage `json:"value"`
	}
	if _, _, err := jsonstrict.Unmarshal(append(append([]byte(`{"value":`), data...), '}'), &reports); err != nil {
		return err
	}
	if len(reports.Value) == 0 || len(reports.Value) > nearparse.MaxModelInstances {
		return errors.New("venice: invalid sealed batch size")
	}
	b.first = reports.Value[0]
	b.models = make([]nearparse.RelayEvidence, len(reports.Value))
	for i, report := range reports.Value {
		fields, err := nearparse.Object(report, &b.models[i], fmt.Sprintf("model_attestations[%d]", i), "ohttp_key_config")
		if err != nil {
			return err
		}
		if len(fields) != 0 {
			return errors.New("venice: unexpected sealed model fields")
		}
	}
	return nil
}

func sameText(a, b string) bool { return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1 }

func parseV4(body []byte, r config.VeniceRoute, n attestation.Nonce) (*attestation.RawAttestation, error) {
	if len(body) > nearparse.MaxGatewayBytes {
		return nil, errors.New("venice: oversized relay evidence")
	}
	var v relayEnvelope
	fields, err := jsonstrict.UnmarshalObject(body, &v, "venice", "ohttp_key_config")
	if err != nil {
		return nil, err
	}
	if len(fields) != 0 || v.Protocol != "near-v4" || v.Model != r.Model || v.Upstream != r.Upstream || v.Provider != "near-ai" || v.Hardware != "intel-tdx" || v.Source != "client" || !sameText(v.Nonce, n.Hex()) {
		return nil, errors.New("venice: unexpected sealed route, fields or challenge")
	}
	models, unknown, err := v.models(r.Upstream, body)
	if err != nil {
		return nil, err
	}
	if v.Server != nil {
		unknown = append(unknown, v.Server.unknown...)
	}
	g := v.Gateway
	if g.Quote == "" || g.Algo != "ed25519" || !sameText(g.Nonce, n.Hex()) || !sameText(g.Data, g.Address+n.Hex()) {
		return nil, errors.New("venice: inconsistent sealed gateway evidence")
	}
	if _, err = e2ee.ParseNearModelKey(g.Address); err != nil {
		return nil, err
	}
	unknown = append(unknown, g.Info.UnknownFields("gateway_attestation")...)
	unknown = append(unknown, g.Events.Log.UnknownFields("gateway_attestation.event_log")...)
	var first *attestation.RawAttestation
	for i := range models {
		raw := models[i].Raw(body)
		raw.Model = r.Model
		if len(models) > 1 {
			raw.ModelInstanceID = models[i].Fields.Info.Info.InstanceID
		}
		raw.GatewayIntelQuote = g.Quote
		raw.GatewayNonceHex = g.Nonce
		raw.GatewayAppCompose = g.Info.Info.TCBInfo.AppCompose
		raw.GatewayEventLog = g.Events.Log.Values()
		raw.GatewaySigningAddress = g.Address
		if first == nil {
			first = raw
			first.UnknownFields = unknown
		} else {
			first.Replicas = append(first.Replicas, raw)
		}
	}
	return first, nil
}

func (v *relayEnvelope) models(upstream string, body []byte) ([]nearparse.Model, []string, error) {
	count := len(v.Reports.models)
	if v.Available != count || v.Evaluated != count || v.Verified != count {
		return nil, nil, errors.New("venice: incomplete sealed batch")
	}
	if err := checkFlat(body, v.Reports.first); err != nil {
		return nil, nil, err
	}
	models := make(nearparse.Models, count)
	for i := range v.Reports.models {
		m := &v.Reports.models[i]
		if m.IntelQuote == "" || m.ModelName != upstream || m.SigningAlgo != "ed25519" || !sameText(m.RequestNonce, v.Nonce) || !sameText(m.SigningAddress, m.SigningPublicKey) {
			return nil, nil, errors.New("venice: inconsistent sealed model evidence")
		}
		if _, err := e2ee.ParseNearModelKey(m.SigningPublicKey); err != nil {
			return nil, nil, err
		}
		// Select collects nested unknown fields with the replica index.
		if _, err := checkAuxiliary(&auxiliaryEvidence{OHTTP: m.OHTTPAttestation, Flat: m.OHTTPKeyConfig}, nil); err != nil {
			return nil, nil, err
		}
		models[i] = m.Model()
	}
	selected, _, unknown, err := models.Select(upstream, "model_attestations")
	return selected, unknown, err
}

// Venice repeats the first report at the top level. Compare the complete
// evidence, including the optional manager and required OHTTP fields.
func checkFlat(body, first []byte) error {
	flat, err := jsonstrict.RawFields(body)
	if err != nil {
		return err
	}
	nested, err := jsonstrict.RawFields(first)
	if err != nil {
		return err
	}
	for _, k := range []string{"model_name", "signing_address", "signing_algo", "signing_public_key", "request_nonce", "intel_quote", "nvidia_payload", "event_log", "info", "ohttp_attestation", "compose_manager_attestation", "ohttp_key_config"} {
		if subtle.ConstantTimeCompare(flat[k], nested[k]) != 1 {
			return errors.New("venice: conflicting flat and nested model evidence")
		}
	}
	return nil
}

// NearVerifier checks the relay layout without a TLS fingerprint. The
// gateway address never authorizes the model encryption key.
type NearVerifier struct{ Gateway bool }

// VerifyReportData checks the address and challenge from the signed quote.
func (v NearVerifier) VerifyReportData(data [64]byte, raw *attestation.RawAttestation, n attestation.Nonce) (string, error) {
	address := raw.SigningAddress
	if v.Gateway {
		address = raw.GatewaySigningAddress
	} else if raw.SigningAlgo != "ed25519" || !sameText(address, raw.SigningKey) {
		return "", errors.New("venice: inconsistent Ed25519 key")
	}
	key, err := hex.DecodeString(address)
	if err != nil || subtle.ConstantTimeCompare(key, data[:32]) != 1 || subtle.ConstantTimeCompare(n[:], data[32:]) != 1 {
		return "", errors.New("venice: REPORTDATA does not bind the Ed25519 address and client nonce")
	}
	return "REPORTDATA binds Ed25519 address and client nonce", nil
}
