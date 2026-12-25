package verify

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/13rac1/teep/internal/attestation"
	"github.com/13rac1/teep/internal/e2ee"
	"github.com/13rac1/teep/internal/provider"
)

func (o *Options) usesAuthorization() bool {
	return o.prov.UsesAuthorization(!nearTLSOnly(o))
}

// The standalone diagnostic always encrypts, even when proxy E2EE is off.
func (o *Options) pendingVeniceProbe() bool {
	return o.usesAuthorization() && !o.prov.UsesTLSBinding && o.liveKeyProbe()
}

func (o *Options) liveKeyProbe() bool {
	return !o.Offline && !o.replay && o.CapturedE2EE == nil && o.Provider.APIKey != ""
}

func (o *Options) pendingGatewayProbe() bool {
	return !o.usesAuthorization() && o.prov.E2EETest == provider.E2EETestACIv2 && o.liveKeyProbe()
}

func runGatewayProbe(ctx context.Context, o *Options, raw *attestation.RawAttestation, report *attestation.VerificationReport, admission attestation.AdmissionTime) *attestation.E2EETestResult {
	now := o.VerificationTime
	if now.IsZero() {
		now = time.Now()
	}
	if raw.BackendFormat != attestation.FormatACI1 || raw.ACICanonicalReport {
		slog.WarnContext(ctx, "ACI probe requires compatibility evidence")
		return &attestation.E2EETestResult{Detail: "ACI probe requires compatibility evidence"}
	}
	if err := checkProbeKey(raw, report, admission, now); err != nil {
		slog.WarnContext(ctx, "ACI E2EE probe refused", "reason", err)
		return &attestation.E2EETestResult{Detail: err.Error()}
	}
	return evidenceE2EEOutcome(ctx, o, raw)
}

func runVeniceProbe(ctx context.Context, o *Options, route provider.ResolvedRoute, raw *attestation.RawAttestation, report *attestation.VerificationReport, admission attestation.AdmissionTime) *attestation.E2EETestResult {
	now := o.VerificationTime
	if now.IsZero() {
		now = time.Now()
	}
	if err := checkVeniceProbe(o.ModelName, raw, report, admission, now); err != nil {
		slog.WarnContext(ctx, "Venice E2EE probe refused", "reason", err)
		return &attestation.E2EETestResult{Detail: err.Error()}
	}
	return probeVeniceKey(ctx, o, route, raw)
}

// probeVeniceKey owns one unpinned client. The shared request path records
// the exchange when capture is enabled.
func probeVeniceKey(ctx context.Context, o *Options, route provider.ResolvedRoute, raw *attestation.RawAttestation) *attestation.E2EETestResult {
	client := e2eeTestClient(ctx)
	defer client.CloseIdleConnections()
	probe, _, err := testStandaloneInference(ctx, o, route, raw, e2ee.NearModelKey{}, nil, client)
	if err != nil {
		return &attestation.E2EETestResult{Attempted: true, Err: err}
	}
	return probe.e2ee
}

func checkVeniceProbe(model string, raw *attestation.RawAttestation, report *attestation.VerificationReport, admission attestation.AdmissionTime, now time.Time) error {
	if model == "" || raw.Model != model || report.Model != model {
		return errors.New("E2EE probe model mismatch")
	}
	return checkProbeKey(raw, report, admission, now)
}

func checkProbeKey(raw *attestation.RawAttestation, report *attestation.VerificationReport, admission attestation.AdmissionTime, now time.Time) error {
	if report.Blocked() {
		return errors.New("E2EE probe skipped because verification failed")
	}
	if raw.SigningKey == "" || !report.ReportDataBindingPassed() {
		return errors.New("E2EE probe needs an attested key")
	}
	if report.ACIKeysetExpired(now) {
		return errors.New("E2EE probe needs a current ACI keyset")
	}
	if report.BackendFormat == attestation.FormatACI1 {
		custody := false
		for _, f := range report.Factors {
			if f.Name == attestation.FactorACIKeyCustody {
				custody = f.Status == attestation.Pass
				break
			}
		}
		if !custody {
			return errors.New("E2EE probe needs verified ACI key custody")
		}
	}
	return admission.Check(now)
}
