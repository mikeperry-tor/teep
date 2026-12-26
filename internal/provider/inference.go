package provider

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/13rac1/teep/internal/attestation"
	"github.com/13rac1/teep/internal/e2ee"
	"github.com/13rac1/teep/internal/jsonstrict"
	"github.com/13rac1/teep/internal/provider/aci"
)

// ACISuiteRequirement records the minimum encryption suite for one request
// across all attempts. ACI E2EE §10.1 forbids a retry with v2 after v2.1.
type ACISuiteRequirement struct {
	requireV21 bool
}

// Check applies the requirement before each encrypted ACI attempt.
func (r *ACISuiteRequirement) Check(report *attestation.VerificationReport) error {
	if r.requireV21 && report.ACIV21Key == "" {
		return errors.New("the ACI retry requires an authenticated v2.1 key")
	}
	r.requireV21 = report.ACIV21Key != ""
	return nil
}

// InferenceInput contains request data and the key from an acquired authorization.
// Callers must authenticate the key before preparing an attempt.
type InferenceInput struct {
	Model         string
	Body          []byte
	SigningKey    string                    // Non-NEAR protocol key.
	BackendFormat attestation.BackendFormat // Format of the attestation that authorized SigningKey.
	ModelKey      e2ee.NearModelKey         // NEAR key from the acquired authorization.
	// The canonical keyset authorizes either v2 with SigningKey or v2.1 with the X25519 key.
	ACIV2Permitted bool
	ACIV21Key      string
	ACIV21KeyID    string
	// ACISessionIDs are the attested sessions of the acquired authorization;
	// a Phala Cloud request pins them (aci.PinSessions).
	ACISessionIDs     []string
	Path, ContentType string
	Stream            bool
	Endpoint          e2ee.EndpointType
}

// PrepareInference uses the provider's production encryptor and preparer for
// both proxy and standalone attempts. The caller owns the returned sessions.
func PrepareInference(ctx context.Context, prov *Provider, route ResolvedRoute, input *InferenceInput) (*http.Request, e2ee.EncryptResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, e2ee.EncryptResult{}, err
	}
	if route.Authority() == "" {
		return nil, e2ee.EncryptResult{}, errors.New("inference requires a resolved route")
	}
	if (prov.NearV4Selected != nil || prov.UsesNearV4(input.Model)) && (input.Model == "" || !prov.E2EE || route.Authority() != prov.StaticRoute.Authority()) {
		return nil, e2ee.EncryptResult{}, errors.New("invalid NEAR v4 selection context")
	}
	if prov.ACISessions {
		// Check the original bytes before pin insertion can change JSON strings.
		if prov.E2EE && input.ACIV21Key != "" {
			if err := e2ee.ValidateACIJSON(input.Body); err != nil {
				return nil, e2ee.EncryptResult{}, errors.New("invalid ACI v2.1 request JSON")
			}
		}
		// Every request of a provider with ACI/1 sessions is served only
		// through a verified attested session; without one the request
		// fails here.
		pinned, err := aci.PinSessions(input.Body, input.ACISessionIDs)
		if err != nil {
			return nil, e2ee.EncryptResult{}, err
		}
		in := *input
		in.Body = pinned
		input = &in
	}
	encrypted := e2ee.EncryptResult{Body: input.Body}
	if prov.E2EE {
		if prov.Encryptor == nil {
			return nil, e2ee.EncryptResult{}, errors.New("inference requires an encryptor")
		}
		var err error
		switch {
		case prov.NearV4RelayModel != nil && prov.UsesNearV4(input.Model):
			encrypted, err = sealRelayedChat(prov, input)
		case prov.UsesNearV4(input.Model):
			if input.Endpoint != e2ee.EndpointChat || !prov.RoutesByModelKey || prov.AuthorizationKey != AuthorizationKeyNearModel || !prov.UsesTLSBinding {
				return nil, e2ee.EncryptResult{}, e2ee.ErrEndpointNotCovered
			}
			encrypted, err = e2ee.SealNearChat(input.Body, input.ModelKey, input.Path, input.Model, input.Stream)
		default:
			encrypted, err = encryptInference(prov, input)
		}
		if err != nil {
			return nil, e2ee.EncryptResult{}, err
		}
	} else if prov.ACISessions {
		digest, err := aci.ForwardedRequestHash(input.Body)
		if err != nil {
			return nil, e2ee.EncryptResult{}, err
		}
		encrypted.ACIForwardedHash = digest
	}
	if !prov.UsesTLSBinding && prov.AuthorizationKey == AuthorizationKeyVenice && encrypted.Session == nil && encrypted.NearV4 == nil {
		e2ee.ZeroSessions(encrypted.Session, encrypted.Chutes, encrypted.EHBP)
		return nil, e2ee.EncryptResult{}, errors.New("key-only inference requires an encryption session")
	}
	req, err := prepareInferenceRequest(ctx, prov, route, input, &encrypted)
	if err != nil {
		encrypted.NearV4.Zero()
		e2ee.ZeroSessions(encrypted.Session, encrypted.Chutes, encrypted.EHBP)
		return nil, e2ee.EncryptResult{}, err
	}
	return req, encrypted, nil
}

func prepareInferenceRequest(ctx context.Context, prov *Provider, route ResolvedRoute, input *InferenceInput, encrypted *e2ee.EncryptResult) (*http.Request, error) {
	var body io.Reader = bytes.NewReader(encrypted.Body)
	if encrypted.BodyReader != nil {
		body = encrypted.BodyReader
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, route.BaseURL()+input.Path, body)
	if err != nil {
		return nil, err
	}
	req.GetBody = nil
	req.Header.Set("Content-Type", input.ContentType)
	SetUserAgent(req)
	SetEHBPHeaders(req, encrypted.EHBP)
	authenticated := PreparationData{ModelKey: input.ModelKey}
	if err := PrepareInferenceHeaders(req, prov, encrypted.Session, encrypted.Chutes, input.Stream, input.Path, authenticated); err != nil {
		return nil, err
	}
	if v := encrypted.NearV4; v != nil {
		if prov.NearV4RelayModel != nil {
			req.Header.Set("X-Venice-Model-Id", input.Model)
			req.Header.Set("X-Venice-Tee-E2ee-Version", "near-v4")
			req.Header.Set("X-Venice-Tee-Signing-Algo", "ed25519")
			req.Header.Set("X-Venice-Tee-Client-Pub-Key", v.ReplyKey())
			req.Header.Set("X-Venice-Tee-Model-Pub-Key", input.ModelKey.Hex())
			return req, nil
		}
		req.Header.Set("X-Encryption-Version", "4")
		req.Header.Set("X-Client-Pub-Key", v.ReplyKey())
		req.Header.Set("X-Signing-Algo", "ed25519")
		req.Header.Set("X-No-Aliasing", "true")
	}
	return req, nil
}

// ReceiptRequestHash returns the sha256 that request.received of an ACI/1
// receipt must state for a prepared request: for E2EE v2 or v2.1, the restored
// request that the session recorded; for a request without encryption, the
// wire body, which the gateway hashes as received. It returns nil when teep
// cannot reproduce the gateway's form, or for another encryption protocol.
func ReceiptRequestHash(encrypted *e2ee.EncryptResult) *[32]byte {
	if s, ok := encrypted.Session.(*e2ee.ACIv2Session); ok {
		return s.RestoredRequestHash()
	}
	if encrypted.NearV4 != nil || encrypted.Session != nil || encrypted.Chutes != nil || encrypted.EHBP != nil || encrypted.BodyReader != nil {
		return nil
	}
	sum := sha256.Sum256(encrypted.Body)
	return &sum
}

// encryptInference keeps NEAR requests on the validated-key interface. Missing
// typed material fails closed; it never reparses a different string key.
func encryptInference(prov *Provider, input *InferenceInput) (e2ee.EncryptResult, error) {
	if prov.AuthorizationKey == AuthorizationKeyNearModel {
		encryptor, ok := prov.Encryptor.(interface {
			EncryptRequestWithModelKey([]byte, e2ee.NearModelKey, e2ee.EndpointType) (e2ee.EncryptResult, error)
		})
		if !ok {
			return e2ee.EncryptResult{}, errors.New("NEAR inference requires a validated-key encryptor")
		}
		return encryptor.EncryptRequestWithModelKey(input.Body, input.ModelKey, input.Endpoint)
	}
	return prov.Encryptor.EncryptRequest(input.Body, &attestation.RawAttestation{
		SigningKey: input.SigningKey, BackendFormat: input.BackendFormat,
		ACICanonicalReport: prov.ACISessions, ACIV2Permitted: input.ACIV2Permitted,
		ACIV21Key: input.ACIV21Key, ACIV21KeyID: input.ACIV21KeyID,
	}, input.Endpoint)
}

// SetEHBPHeaders sets EHBP headers on the upstream request.
// Connection lifetime is intentionally left to the SPKI-pinned transport,
// which may safely pool connections authenticated during their TLS handshake.
func SetEHBPHeaders(req *http.Request, ehbp *e2ee.EHBPSession) {
	if ehbp != nil {
		req.Header.Set("Ehbp-Encapsulated-Key", ehbp.EncapKeyHex())
		req.ContentLength = -1 // Let net/http select framing for the negotiated protocol.
	}
}

// PrepareInferenceHeaders injects auth and E2EE headers into the upstream request.
// It builds protocol-specific headers from the Decryptor via type switch, then
// delegates to the provider's Preparer. When no Preparer is configured, it sets
// only the Authorization header.
func PrepareInferenceHeaders(req *http.Request, prov *Provider, session e2ee.Decryptor, meta *e2ee.ChutesE2EE, stream bool, endpointPath string, authenticated PreparationData) error {
	if prov.Preparer == nil {
		if _, ok := session.(*e2ee.ACIv2Session); ok {
			return errors.New("ACI encryption requires a request preparer")
		}
		if prov.RoutesByModelKey {
			return errors.New("a provider that routes by model key requires an authenticated request preparer")
		}
		if prov.APIKey != "" {
			req.Header.Set("Authorization", "Bearer "+prov.APIKey)
		}
		return nil
	}

	// nil session: plaintext or Chutes (Chutes headers are in meta, not session).
	var e2eeHeaders http.Header
	switch s := session.(type) {
	case *e2ee.VeniceSession:
		e2eeHeaders = make(http.Header)
		e2eeHeaders.Set("X-Venice-Tee-Client-Pub-Key", s.ClientPubKeyHex())
		e2eeHeaders.Set("X-Venice-Tee-Model-Pub-Key", s.ModelKeyHex())
		e2eeHeaders.Set("X-Venice-Tee-Signing-Algo", "ecdsa")
	case *e2ee.ACIv2Session:
		e2eeHeaders = make(http.Header)
		for name, value := range s.Headers() {
			e2eeHeaders.Set(name, value)
		}
	case *e2ee.NearCloudSession:
		e2eeHeaders = make(http.Header)
		e2eeHeaders.Set("X-Signing-Algo", "ed25519")
		e2eeHeaders.Set("X-Client-Pub-Key", s.ClientEd25519PubHex())
		e2eeHeaders.Set("X-Encryption-Version", "3")
		e2eeHeaders.Set("X-Encrypt-All-Fields", "true")
	}
	return prov.Preparer.PrepareRequest(req, e2eeHeaders, meta, stream, endpointPath, authenticated)
}

// sealRelayedChat authenticates the upstream ID in both copies of the
// request. Only the relay routing header uses the public ID.
func sealRelayedChat(p *Provider, in *InferenceInput) (e2ee.EncryptResult, error) {
	if in.Endpoint != e2ee.EndpointChat || in.Path != "/api/v1/chat/completions" || p.AuthorizationKey != AuthorizationKeyVenice || p.UsesTLSBinding || in.BackendFormat != attestation.FormatNear {
		return e2ee.EncryptResult{}, e2ee.ErrEndpointNotCovered
	}
	var selector struct {
		Model string `json:"model"`
	}
	if _, err := jsonstrict.UnmarshalObject(in.Body, &selector, "request"); err != nil || selector.Model != in.Model {
		return e2ee.EncryptResult{}, errors.New("sealed chat model differs from relay route")
	}
	fields, err := jsonstrict.RawFields(in.Body)
	if err != nil {
		return e2ee.EncryptResult{}, errors.New("invalid sealed chat request")
	}
	upstream := p.NearV4RelayModel(in.Model)
	model, err := json.Marshal(upstream)
	if err != nil {
		return e2ee.EncryptResult{}, err
	}
	fields["model"] = model
	body, err := json.Marshal(fields)
	if err != nil {
		return e2ee.EncryptResult{}, errors.New("cannot encode sealed chat request")
	}
	defer clear(body)
	return e2ee.SealNearChat(body, in.ModelKey, "/v1/chat/completions", upstream, in.Stream)
}
