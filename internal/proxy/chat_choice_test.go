package proxy

import (
	"github.com/13rac1/teep/internal/provider"
	"testing"
)

func TestSingleEncryptedChatBeforeRewrite(t *testing.T) {
	for _, prov := range []*provider.Provider{{E2EE: true, E2EETest: provider.E2EETestVenice}, {E2EE: true, AuthorizationKey: provider.AuthorizationKeyNearModel}} {
		for _, member := range []string{`"n":2,"\u006e":1`, `"N":2`, `"n":null`, `"n":2`} {
			body := []byte(`{"model":"p:m","messages":[],` + member + `}`)
			if out, err := chatEndpoint.normalizeModel(prov, "application/json", body, "m"); err == nil || out != nil {
				t.Error("invalid n passed model rewriting")
			}
		}
		prov.E2EE = false
		if _, err := chatEndpoint.normalizeModel(prov, "application/json", []byte(`{"model":"p:m","n":2}`), "m"); err != nil {
			t.Error(err)
		}
	}
}
