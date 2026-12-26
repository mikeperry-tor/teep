package config

import (
	"slices"
	"testing"

	"github.com/13rac1/teep/internal/attestation"
)

func TestVeniceRoutes(t *testing.T) {
	const origin = "https://API.VENICE.AI.:443"
	defaults, err := CompileVeniceRoutes(origin, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(defaults.byModel) != 10 {
		t.Fatal("wrong number of December routes")
	}
	count := map[attestation.BackendFormat]int{}
	for _, r := range defaults.byModel {
		count[r.Format]++
	}
	if count[attestation.FormatDstack] != 5 || count[attestation.FormatACI1] != 5 {
		t.Fatal("wrong evidence requirements")
	}
	for _, model := range []string{"e2ee-qwen3-5-122b-a10b", "e2ee-glm-5-2-p", "E2EE-GLM-5-3-P", "z-ai/glm-5.3"} {
		if _, err := defaults.Resolve(model); err == nil {
			t.Fatal("accepted unlisted model")
		}
	}
	route := VeniceRoute{"alias", "vendor/model", "v1", attestation.FormatDstack}
	input := []VeniceRoute{route}
	for _, authority := range []string{origin, "https://custom.example"} {
		input[0] = route
		compiled, err := CompileVeniceRoutes(authority, input)
		if err != nil {
			t.Fatal(err)
		}
		input[0].Format = attestation.FormatACI1
		actual, err := compiled.Resolve(route.Model)
		if err != nil || actual != route {
			t.Fatal("route changed after construction")
		}
		if _, err := compiled.Resolve("e2ee-glm-5-3-p"); err == nil {
			t.Fatal("defaults leaked into replacement")
		}
	}
	for _, origin := range []string{"https://custom.example", "https://api.venice.ai:444", "https://api.venice.ai/path", "http://api.venice.ai"} {
		if _, err := CompileVeniceRoutes(origin, nil); err == nil {
			t.Fatal("defaults leaked to another origin")
		}
	}
	for _, routes := range [][]VeniceRoute{{}, {route, route}, {route, input[0]}, {{"*", "id", "v1", "dstack"}}, {{"id", "../id", "v1", "dstack"}}, {{"id", "id", "near-v4", "dstack"}}, {{"id", "id", "v1", "auto"}}} {
		if _, err := CompileVeniceRoutes(origin, routes); err == nil {
			t.Errorf("accepted invalid routes %v", routes)
		}
	}
}

func TestVeniceSealedPolicy(t *testing.T) {
	r := VeniceRoute{"alias", "org/model", "near-v4", attestation.FormatNear}
	if _, err := CompileVeniceRoutes("https://api.venice.ai", []VeniceRoute{r}); err != nil {
		t.Fatal(err)
	}
	if CheckVeniceEncryption([]VeniceRoute{r}) == nil {
		t.Fatal("allowed disabled encryption")
	}
	cfg := &Config{}
	for _, f := range []attestation.BackendFormat{attestation.FormatDstack, attestation.FormatNear} {
		if slices.Contains(MergedAllowFail("venice", f, cfg, false), attestation.FactorCMActions) != (f == attestation.FormatNear) {
			t.Fatal("unexpected action policy")
		}
	}
	cfg.ProviderAllowFail = map[string][]string{"venice": {}}
	if len(MergedAllowFail("venice", r.Format, cfg, false)) != 0 {
		t.Fatal("ignored explicit policy")
	}
}
