// Package venice implements the Attester and RequestPreparer interfaces for
// Venice AI's TEE attestation and E2EE API.
//
// Venice attestation endpoint:
//
//	GET {base_url}/api/v1/tee/attestation?model={model}&nonce={nonce}
//	Authorization: Bearer {api_key}
//
// Venice E2EE request headers (PrepareRequest):
//
//	X-Venice-TEE-Client-Pub-Key: {session_public_key_hex}
//	X-Venice-TEE-Model-Pub-Key:  {model_signing_key_hex}
//	X-Venice-TEE-Signing-Algo:   ecdsa
//	Authorization:               Bearer {api_key}
package venice

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"slices"

	"github.com/13rac1/teep/internal/attestation"
	"github.com/13rac1/teep/internal/config"
	"github.com/13rac1/teep/internal/e2ee"
	"github.com/13rac1/teep/internal/formatdetect"
	"github.com/13rac1/teep/internal/jsonstrict"
	"github.com/13rac1/teep/internal/provider"
	"github.com/13rac1/teep/internal/provider/aci"
	"github.com/13rac1/teep/internal/provider/nearparse"
)

// attestationPath is the Venice API path for TEE attestation.
const attestationPath = "/api/v1/tee/attestation"

// Venice sends a bounded event array or its JSON string encoding.
type eventLogFlexible struct{ nearparse.EventLog }

func (e *eventLogFlexible) UnmarshalJSON(data []byte) error {
	if len(data) > 0 && data[0] == '"' {
		var encoded nearparse.EncodedEventLog
		if err := encoded.UnmarshalJSON(data); err != nil {
			return err
		}
		e.EventLog = encoded.Log
		return nil
	}
	return e.EventLog.UnmarshalJSON(data)
}

type attestationResponse struct {
	Manager        *nearparse.ComposeManagerAttestation `json:"compose_manager_attestation,omitempty"`
	Omitted        *bool                                `json:"gpu_evidence_omitted"`
	Auxiliary      *nearparse.OHTTP                     `json:"ohttp_attestation"`
	Flat           *string                              `json:"ohttp_key_config"`
	Verified       bool                                 `json:"verified"`
	Nonce          string                               `json:"nonce"`
	Model          string                               `json:"model"`
	TEEProvider    string                               `json:"tee_provider"`
	SigningKey     string                               `json:"signing_public_key"`
	SigningAddress string                               `json:"signing_address"`
	IntelQuote     string                               `json:"intel_quote"`
	NvidiaPayload  string                               `json:"nvidia_payload"`

	EventLog           eventLogFlexible        `json:"event_log"`
	Info               nearparse.DecodedInfo   `json:"info"`
	ServerVerification *aci.ServerVerification `json:"server_verification"`
	ModelName          string                  `json:"model_name"`
	UpstreamModel      string                  `json:"upstream_model"`
	SigningAlgo        string                  `json:"signing_algo"`
	TEEHardware        string                  `json:"tee_hardware"`
	NonceSource        string                  `json:"nonce_source"`
	CandidatesAvail    int                     `json:"candidates_available"`
	CandidatesEval     int                     `json:"candidates_evaluated"`

	// Optional copies must agree with the required fields.
	// quote == intel_quote; vm_config == info.vm_config. Venice flattens these.
	// signing_key is an alternate name for signing_public_key used by some backends.
	RequestNonce  string `json:"request_nonce"`
	Quote         string `json:"quote"`
	VMConfig      string `json:"vm_config"`
	DupSigningKey string `json:"signing_key"`
}

// Attester fetches attestation data from Venice's /api/v1/tee/attestation
// endpoint. It sends the client-supplied nonce as a query parameter so Venice
// echoes it back in the response for nonce_match verification.
type Attester struct {
	routes  config.VeniceRoutes
	baseURL string
	apiKey  string
	client  *http.Client
}

// NewAttester returns a Venice Attester configured with the given base URL and
// API key. It freezes the selected routes before sending any requests.
func NewAttester(baseURL, apiKey string, routes []config.VeniceRoute, offline bool) (*Attester, error) {
	compiled, err := config.CompileVeniceRoutes(baseURL, routes)
	if err != nil {
		return nil, err
	}
	return &Attester{
		routes:  compiled,
		baseURL: baseURL,
		apiKey:  apiKey,
		client:  config.NewAttestationClient(offline),
	}, nil
}

// ValidateModel refuses unknown aliases before the proxy reads its caches.
func (a *Attester) ValidateModel(model string) error {
	_, err := a.routes.Resolve(model)
	return err
}

// SetClient replaces the HTTP client used for attestation fetches.
func (a *Attester) SetClient(c *http.Client) { a.client = c }

// FetchAttestation fetches TEE attestation for the given model from Venice.
// The nonce is sent to Venice as a hex string query parameter; Venice echoes it
// back in the response so callers can verify nonce_match.
func (a *Attester) FetchAttestation(ctx context.Context, model string, nonce attestation.Nonce) (*attestation.RawAttestation, error) {
	route, err := a.routes.Resolve(model)
	if err != nil {
		return nil, err
	}
	path := attestationPath
	limit := int64(1 << 20)
	if route.Protocol == "near-v4" {
		path += "/near/4"
		limit = nearparse.MaxGatewayBytes
	}
	endpoint, err := url.Parse(a.baseURL + path)
	if err != nil {
		return nil, fmt.Errorf("venice: parse base URL %q: %w", a.baseURL, err)
	}
	q := endpoint.Query()
	q.Set("model", model)
	q.Set("nonce", nonce.Hex())
	if route.Protocol == "near-v4" {
		q.Set("signing_algo", "ed25519")
	}
	endpoint.RawQuery = q.Encode()

	body, err := provider.FetchAttestationJSON(ctx, a.client, endpoint.String(), a.apiKey, limit)
	if err != nil {
		return nil, fmt.Errorf("venice: %w", err)
	}
	if route.Protocol == "near-v4" {
		return parseV4(body, route, nonce)
	}
	if err := checkEnvelope(body, route); err != nil {
		return nil, err
	}
	if route.Format == attestation.FormatACI1 {
		return aci.Parse(ctx, body, "venice")
	}
	raw, err := parseDstack(ctx, body)
	if err != nil {
		return nil, err
	}
	raw.RequireComposeManager = true
	if subtle.ConstantTimeCompare([]byte(raw.Nonce), []byte(nonce.Hex())) != 1 {
		return nil, errors.New("venice: response nonce does not match client nonce")
	}
	return raw, nil
}

// ParseAttestationResponse detects the attestation format from the JSON body
// and delegates to the matching parser. Venice serves two formats today: the
// original dstack structure (top-level intel_quote, no api_version) and the
// newer ACI/1 structure (api_version == "aci/1"). Detection is delegated to
// formatdetect.Detect, which checks api_version before intel_quote — ACI/1
// bodies also carry a top-level intel_quote, so checking intel_quote first
// would misclassify them as dstack. Any other api_version value (or no
// recognized format at all) is a parse error, never a silent dstack fallback.
func ParseAttestationResponse(ctx context.Context, body []byte) (*attestation.RawAttestation, error) {
	format := formatdetect.Detect(body)
	slog.DebugContext(ctx, "venice format detected", "format", format)

	switch format {
	case attestation.FormatDstack:
		return parseDstack(ctx, body)
	case attestation.FormatACI1:
		return aci.Parse(ctx, body, "venice")
	default:
		if !json.Valid(body) {
			return nil, errors.New("venice: attestation response is not valid JSON")
		}
		if version := formatdetect.APIVersion(body); version != "" {
			return nil, fmt.Errorf("venice: unsupported attestation api_version %q", version)
		}
		return nil, errors.New("venice: unrecognized attestation format (no known format keys found)")
	}
}

// parseDstack unmarshals a Venice dstack-format attestation JSON response
// body into a RawAttestation.
func parseDstack(ctx context.Context, body []byte) (*attestation.RawAttestation, error) {
	var ar attestationResponse
	unknown, missing, err := jsonstrict.Unmarshal(body, &ar)
	if err != nil {
		return nil, fmt.Errorf("venice dstack: unmarshal attestation response: %w", err)
	}

	if err := ar.checkCopies(missing); err != nil {
		return nil, err
	}
	aux, err := checkAuxiliary(&auxiliaryEvidence{OHTTP: ar.Auxiliary, Flat: ar.Flat}, missing)
	if err != nil {
		return nil, err
	}
	unknown = append(unknown, aux...)
	unknown = append(unknown, ar.Info.UnknownFields("venice")...)
	unknown = append(unknown, ar.EventLog.UnknownFields("venice.event_log")...)
	unknown = append(unknown, ar.Manager.UnknownFields("venice")...)
	missing = slices.DeleteFunc(missing, func(name string) bool {
		return name == "quote" || name == "vm_config" || name == "signing_key" || name == "request_nonce"
	})
	events := ar.EventLog.Values()
	aci.LogEventLog(ctx, events, "venice")

	return &attestation.RawAttestation{
		BackendFormat:  attestation.FormatDstack,
		Verified:       ar.Verified,
		Nonce:          ar.Nonce,
		Model:          ar.Model,
		TEEProvider:    ar.TEEProvider,
		SigningKey:     ar.SigningKey,
		SigningAddress: ar.SigningAddress,
		IntelQuote:     ar.IntelQuote,
		NvidiaPayload:  ar.NvidiaPayload,

		TEEHardware:               ar.TEEHardware,
		SigningAlgo:               ar.SigningAlgo,
		UpstreamModel:             ar.UpstreamModel,
		AppName:                   ar.Info.Info.AppName,
		ComposeHash:               ar.Info.Info.ComposeHash,
		OSImageHash:               ar.Info.Info.OSImageHash,
		DeviceID:                  ar.Info.Info.DeviceID,
		AppCompose:                ar.Info.Info.TCBInfo.AppCompose,
		EventLog:                  events,
		ComposeManagerAttestation: ar.Manager.Bytes(),
		EventLogCount:             len(events),
		NonceSource:               ar.NonceSource,
		CandidatesAvail:           ar.CandidatesAvail,
		CandidatesEval:            ar.CandidatesEval,

		UnknownFields: unknown,
		MissingFields: missing,
		RawBody:       body,
	}, nil
}

func (a *attestationResponse) checkCopies(missing []string) error {
	if a.IntelQuote == "" || a.Info.Info.VMConfig == "" || a.SigningKey == "" || a.Nonce == "" {
		return errors.New("venice: missing required dstack evidence")
	}
	if a.Omitted == nil || *a.Omitted != (a.NvidiaPayload == "") {
		return errors.New("venice: inconsistent GPU evidence")
	}
	for _, pair := range []struct{ name, value, required string }{
		{"quote", a.Quote, a.IntelQuote},
		{"vm_config", a.VMConfig, a.Info.Info.VMConfig},
		{"signing_key", a.DupSigningKey, a.SigningKey},
		{"request_nonce", a.RequestNonce, a.Nonce},
	} {
		if !slices.Contains(missing, pair.name) && subtle.ConstantTimeCompare([]byte(pair.value), []byte(pair.required)) != 1 {
			return fmt.Errorf("venice: conflicting %s", pair.name)
		}
	}
	return nil
}

// Preparer injects Venice E2EE headers into an outgoing chat completions
// request. The three required Venice E2EE headers identify the client's
// ephemeral public key, the model's attested signing key, and the algorithm.
type Preparer struct {
	apiKey string
}

// NewPreparer returns a Venice Preparer configured with the given API key.
func NewPreparer(apiKey string) *Preparer {
	return &Preparer{apiKey: apiKey}
}

// PrepareRequest merges pre-built E2EE headers into req and sets Authorization.
func (p *Preparer) PrepareRequest(req *http.Request, e2eeHeaders http.Header, _ *e2ee.ChutesE2EE, _ bool, _ string, _ provider.PreparationData) error {
	req.Header.Set("Authorization", "Bearer "+p.apiKey)
	maps.Copy(req.Header, e2eeHeaders)
	return nil
}

// CloseIdleConnections releases idle connections owned by this component.
func (a *Attester) CloseIdleConnections() { a.client.CloseIdleConnections() }
