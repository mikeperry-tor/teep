package attestation

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func composeDocument(t *testing.T, yaml string) string {
	t.Helper()
	b, err := json.Marshal(map[string]string{"docker_compose_file": yaml})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestComposeMembership(t *testing.T) {
	digest := strings.Repeat("a", 64)
	decoy := "ignored/app@sha256:" + strings.Repeat("b", 64)
	yaml := "# " + decoy + "\nservices:\n  manager:\n    image: ${COMPOSE_MANAGER_IMAGE:-actual/manager@sha256:" + digest + "}\n    command: " + decoy + "\n  tag:\n    image: other/tag:latest\n"
	got := ExtractComposeDigests(composeDocument(t, yaml))
	if len(got.Unknown) != 1 || got.Unknown[0] != "services.*.command" {
		t.Fatal("missing fields outside image schema")
	}
	if len(got.Digests) != 1 || len(got.Repos) != 2 || got.Repos[0] != "actual/manager" || got.Repos[1] != "other/tag" {
		t.Error("image membership must follow service image fields")
	}
}

func TestComposeMembershipOverflow(t *testing.T) {
	var b strings.Builder
	b.WriteString("services:\n")
	for i := range 65 {
		fmt.Fprintf(&b, "  app%d:\n    image: repo/app@sha256:%064x\n", i, i)
	}
	if got := ExtractComposeDigests(composeDocument(t, b.String())); got.Err == nil || len(got.Digests) != 0 {
		t.Error("oversized compose returned partial membership")
	}
}

func TestComposeMembershipRejectsAmbiguity(t *testing.T) {
	good := "img/repo@sha256:" + strings.Repeat("a", 64)
	for _, doc := range []string{
		"services:\n  a: {image: one}\n  a: {image: two}",
		"services: {a: {image: one, image: two}}",
		"include: null\nservices: {a: {image: valid}}",
		"services: {a: {image: valid, extends: file}}",
		"services: {a: {image: valid, build: .}}",
		"services: {a: &a {image: valid}, b: *a}",
		"services: {a: {image: valid}}\n---\nservices: {}",
		"services: {a: {image: valid}}\n---\n[",
		"services: {a: {image: null}}",
		"services: {a: {image: \"${IMAGE}\"}}",
		"services: {a: {image: \"${IMAGE:-tag:latest}\"}}",
		"services: {a: {image: \"" + good + "!\"}}",
		"services: {a: {image: invalid@sha256:bad}}",
	} {
		got := ExtractComposeDigests(composeDocument(t, doc))
		if got.Err == nil || len(got.Images) != 0 {
			t.Errorf("accepted ambiguous compose %q", doc)
		}
	}
}

func TestComposeLiteralDefaults(t *testing.T) {
	for _, name := range []string{"COMPOSE_MANAGER_IMAGE", "OTELCOL_MANAGEMENT_IMAGE"} {
		t.Setenv(name, "wrong/image")
		got := ExtractComposeDigests(composeDocument(t, "services:\n  svc:\n    image: ${"+name+":-registry.test:5000/team/app:release@sha256:"+strings.Repeat("b", 64)+"}"))
		if got.Err != nil || len(got.Images) != 1 || got.Images[0].DefaultVariable != name || got.Images[0].Repository != "registry.test:5000/team/app" {
			t.Errorf("literal default %s: %v", name, got.Err)
		}
	}
}

func FuzzComposeMembership(f *testing.F) {
	f.Add("services: {a: {image: repo/image:tag}}")
	f.Add("services: {a: {image: a, image: b}}")
	f.Add("services: {a: {image: a@sha256:" + strings.Repeat("b", 64) + "}}")
	f.Fuzz(func(t *testing.T, doc string) {
		got := ExtractComposeDigests(composeDocument(t, doc))
		if got.Err != nil && len(got.Images) != 0 {
			t.Fatal("partial result on error")
		}
		if got.Err == nil && len(got.Images) == 0 {
			t.Fatal("empty membership")
		}
	})
}

func TestComposeImageLookups(t *testing.T) {
	digest := strings.Repeat("a", 64)
	ref := func(name string) string { return name + "@sha256:" + digest }
	model := ExtractComposeDigests(composeDocument(t, "services:\n  svc: {image: "+ref("first")+"}\n  duplicate: {image: "+ref("first")+"}\n  local: {image: "+ref("local")+"}"))
	gateway := ExtractComposeDigests(composeDocument(t, "services:\n  gateway: {image: "+ref("second")+"}\n  same: {image: "+ref("first")+"}"))
	policy := &SupplyChainPolicy{Images: []ImageProvenance{{Repo: "local", Provenance: ComposeBindingOnly, ModelTier: true}}}
	inventory := ComposeComponents(&model, &gateway, policy)
	if len(inventory.Images) != 5 || !inventory.Images[3].Gateway || inventory.Images[0].Gateway {
		t.Fatal("lost service or tier")
	}
	rc, hits := rekorIndexServer(t)
	memo := NewSupplyChainMemo()
	var checked []string
	sig, _ := inventory.LookUp(func(b ImageBatch) ([]SigstoreResult, []RekorProvenance) {
		checked = append(checked, b.Repositories[digest])
		results := memo.CheckSigstoreDigests(t.Context(), rc, b.Digests)
		return results, memo.FetchRekorForResults(t.Context(), rc, results, b.Repositories, policy)
	})
	if strings.Join(checked, ",") != "first,second" || len(sig) != 2 || hits[digest] != 1 {
		t.Fatalf("repositories=%v, results=%d searches=%d", checked, len(sig), hits[digest])
	}
	in := &ReportInput{Inventory: inventory, SupplyChainPolicy: policy, Rekor: []RekorProvenance{{Digest: digest}}}
	in.Sigstore = []SigstoreResult{{Digest: digest, OK: true}}
	if evalSigstoreVerification(in)[0].Status != Fail {
		t.Fatal("missing final Sigstore result passed")
	}
	if !strings.Contains(missingSigner(in), "second") {
		t.Fatal("the first repository satisfied the second")
	}
	in.Rekor = append(in.Rekor, RekorProvenance{Digest: digest, batch: 1})
	if missingSigner(in) != "" {
		t.Fatal("unexpected extra signer requirement")
	}
}

func TestComposeMembershipInvalidDocumentBlocks(t *testing.T) {
	for _, doc := range []string{"", "services: {x: {image: a}}", `{"docker_compose_file":"services: {}","docker_compose_file":"services: {}"}`, `{"docker_compose_file":null}`} {
		model := ExtractComposeDigests(doc)
		inv := ComposeComponents(&model, &ComposeDigests{}, nil)
		if inv.Err == nil {
			t.Error("invalid document accepted")
		}
		inv.LookUp(func(ImageBatch) ([]SigstoreResult, []RekorProvenance) {
			t.Fatal("lookup on malformed input")
			return nil, nil
		})
		report := BuildReport(&ReportInput{Raw: &RawAttestation{}, Inventory: inv, SupplyChainPolicy: NoSupplyChainPolicy(), AllowFail: DefaultAllowFail})
		blocked := false
		for _, f := range report.BlockedFactors() {
			if f.Name == FactorEvidenceVerified {
				blocked = true
			}
		}
		if !blocked {
			t.Error("invalid compose did not block")
		}
	}
}

func TestComposeLoggingExtension(t *testing.T) {
	const header = "x-cvm-logging: &log {driver: local}\nservices:\n  app:\n"
	if got := ExtractComposeDigests(composeDocument(t, header+"    image: app\n    logging: *log")); got.Err != nil {
		t.Fatal(got.Err)
	}
	if got := ExtractComposeDigests(composeDocument(t, header+"    image: *log")); got.Err == nil {
		t.Error("alias selected an image")
	}
}

func TestComposeOnlyGatewayCoverage(t *testing.T) {
	policy := &SupplyChainPolicy{Images: []ImageProvenance{{Repo: "local", Provenance: ComposeBindingOnly}}}
	gateway := ExtractComposeDigests(composeDocument(t, "services: {gateway: {image: local@sha256:"+strings.Repeat("c", 64)+"}}"))
	model := ComposeDigests{}
	in := &ReportInput{Raw: &RawAttestation{BackendFormat: FormatACI1}, SupplyChainPolicy: policy, Inventory: ComposeComponents(&model, &gateway, policy)}
	in.Inventory.LookUp(func(ImageBatch) ([]SigstoreResult, []RekorProvenance) { t.Fatal("diagnostic lookup"); return nil, nil })
	got := findFactor(t, BuildReport(in), FactorSigstoreVerify)
	if got.Status != Fail || !strings.Contains(got.Detail, "inference host") {
		t.Error("gateway hid missing host evidence")
	}
	digest := strings.Repeat("a", 64)
	model = ExtractComposeDigests(composeDocument(t, "services: {model: {image: required@sha256:"+digest+"}}"))
	in.Raw.BackendFormat = FormatNear
	in.Inventory = ComposeComponents(&model, &gateway, policy)
	rc, hits := rekorIndexServer(t)
	memo := NewSupplyChainMemo()
	for _, inv := range []ComposeInventory{in.Inventory, ComposeComponents(&gateway, &model, policy)} {
		inv.LookUp(func(b ImageBatch) ([]SigstoreResult, []RekorProvenance) {
			results := memo.CheckSigstoreDigests(t.Context(), rc, b.Digests)
			return results, memo.FetchRekorForResults(t.Context(), rc, results, b.Repositories, policy)
		})
	}
	if len(hits) != 1 || hits[digest] != 1 {
		t.Fatal("expected one required lookup and zero diagnostic requests")
	}
	in.Sigstore = []SigstoreResult{{Digest: digest, OK: true}}
	got = findFactor(t, BuildReport(in), FactorSigstoreVerify)
	if got.Status != Pass || !strings.Contains(got.Detail, "not refreshed") {
		t.Error("missing diagnostic status")
	}
}

func TestGatewayImagesCannotSatisfyHostChecks(t *testing.T) {
	digest, fp := strings.Repeat("a", 64), strings.Repeat("b", 64)
	gateway := ExtractComposeDigests(composeDocument(t, "services:\n  proxy: {image: example/gateway@sha256:"+digest+"}"))
	policy := &SupplyChainPolicy{Images: []ImageProvenance{{Repo: "example/gateway", GatewayTier: true, Provenance: SigstorePresent, KeyFingerprint: fp, ProviderSignerTrusted: true}}}
	in := &ReportInput{Raw: &RawAttestation{}, SupplyChainPolicy: policy, Inventory: ComposeComponents(&ComposeDigests{}, &gateway, policy), Sigstore: []SigstoreResult{{Digest: digest, OK: true}}, Rekor: []RekorProvenance{{Digest: digest, KeyFingerprint: fp, SETVerified: true, InclusionVerified: true}}}
	names := []string{FactorProviderSigner, FactorComponentSignature, FactorSigstoreVerify, FactorBuildTransparency}
	check := func(want Status, enforced bool, reason string) {
		t.Helper()
		r := BuildReport(in)
		for _, name := range names {
			f := findFactor(t, r, name)
			if f.Status != want || f.Enforced != enforced || !strings.Contains(f.Detail, reason) {
				t.Errorf("%s got %v enforced=%v detail=%s", name, f.Status, f.Enforced, f.Detail)
			}
		}
	}
	check(Pass, true, "")
	in.Raw.BackendFormat = FormatACI1
	check(Fail, true, "inference host")
	in.AllowFail = names
	check(Fail, false, "inference host")
	in.Sigstore[0].OK = false
	in.Sigstore[0].Status = 404
	in.Rekor = nil
	f := findFactor(t, BuildReport(in), FactorSigstoreVerify)
	if f.Status != Fail || !strings.Contains(f.Detail, "Rekor returned no entries") || strings.Contains(f.Detail, "HTTP 404") {
		t.Error("lost gateway lookup failure")
	}
	policy.Images[0].Provenance = ComposeBindingOnly
	in.Inventory = ComposeComponents(&ComposeDigests{}, &gateway, policy)
	in.Sigstore = nil
	in.Rekor = nil
	check(Fail, false, "inference host")
	policy.Images = append(policy.Images, ImageProvenance{Repo: "example/model", ModelTier: true, Provenance: FulcioSigned})
	in.Inventory = ComposeComponents(&ComposeDigests{}, &gateway, policy)
	check(Fail, false, "inference host")
	report := BuildReport(in)
	for _, name := range names {
		f := findFactor(t, report, name)
		if strings.Contains(f.Detail, "Rekor") {
			t.Errorf("%s claimed a lookup for a compose-only gateway", name)
		}
	}
}
