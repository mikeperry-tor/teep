package venice

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"

	"github.com/13rac1/teep/internal/jsonstrict"
	"github.com/13rac1/teep/internal/provider/nearparse"
)

// relayMetadata describes Venice's own verification claims. Teep checks
// their schema but derives all verification results from the evidence.
type relayMetadata struct {
	Gateway       relayClaims   `json:"gateway"`
	Model         relayClaims   `json:"model"`
	Limitations   []string      `json:"limitations"`
	Nvidia        relayValidity `json:"nvidia"`
	TDX           relayValidity `json:"tdx"`
	PolicyVersion string        `json:"policy_version"`
	SDKVersion    string        `json:"sdk_version"`
	Protocol      string        `json:"protocol"`
	Duration      int           `json:"verificationDurationMs"`
	VerifiedAt    string        `json:"verifiedAt"`
	unknown       []string
}

type relayValidity struct {
	Valid bool `json:"valid"`
}

type relayClaims struct {
	AdvisoryIDs    []string `json:"advisory_ids"`
	ComposeManager *struct {
		AdvisoryIDs []string `json:"advisory_ids"`
		TCBStatus   string   `json:"tcb_status"`
	} `json:"compose_manager,omitempty"`
	Deployment struct {
		AppID       string `json:"app_id"`
		ComposeHash string `json:"compose_hash"`
		KeyProvider struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"key_provider"`
		MRKMS       string `json:"mr_kms"`
		OSImageHash string `json:"os_image_hash"`
	} `json:"deployment"`
	Approval struct {
		Status string `json:"status"`
	} `json:"deployment_approval"`
	Provenance string `json:"deployment_provenance"`
	GPU        string `json:"gpu_evidence"`
	Hardware   struct {
		AdvisoryIDs []string `json:"advisory_ids"`
		GPU         string   `json:"gpu_evidence,omitempty"`
		Status      string   `json:"status"`
		TCBStatus   string   `json:"tcb_status"`
	} `json:"hardware"`
	Address     string `json:"signing_address"`
	TCBStatus   string `json:"tcb_status"`
	Transport   string `json:"transport,omitempty"`
	UpstreamTLS *struct {
		ObservedBy string `json:"observed_by"`
		Status     string `json:"status"`
	} `json:"upstream_tls,omitempty"`
	Verified bool `json:"verified"`
	Workload struct {
		ComposeHash string `json:"compose_hash"`
		MRConfigID  string `json:"mrconfigid"`
		MRTD        string `json:"mrtd"`
		RTMR0       string `json:"rtmr0"`
		RTMR1       string `json:"rtmr1"`
		RTMR2       string `json:"rtmr2"`
	} `json:"workload_identity"`
}

func (m *relayMetadata) UnmarshalJSON(data []byte) error {
	type fields relayMetadata
	var out fields
	unknown, missing, err := jsonstrict.Unmarshal(data, &out)
	if err != nil || len(missing) != 0 || out.Protocol != "near-v4" {
		return errors.New("venice: invalid sealed verification metadata")
	}
	// A null value can satisfy a presence check and leave a zero value
	// in the decoded struct. Check all tokens, including array elements.
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil || tok == nil {
			return errors.New("venice: invalid or null value in sealed verification metadata")
		}
	}
	out.unknown = nearparse.Prefix("venice.server_verification", unknown)
	*m = relayMetadata(out)
	return nil
}
