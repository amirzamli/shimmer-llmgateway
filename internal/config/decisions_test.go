package config

import (
	"fmt"
	"testing"
)

func TestDecisionConfigRoundTrip(t *testing.T) {
	cfg := mustParse(t, `
[providers.localjudge]
base_url = "http://localhost:9999/v1"
style = "systemone"
decision_path = "/custom/decide"
models = ["local"]
[[instances]]
alias = "local"
template = "localjudge"
`)
	cloned := cfg.Clone()
	data, err := Marshal(cloned)
	if err != nil {
		t.Fatal(err)
	}
	reloaded, err := Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := reloaded.Templates["localjudge"]
	if tmpl.Style != StyleSystemOne || tmpl.DecisionPath != "/custom/decide" {
		t.Fatalf("lost config: %+v", tmpl)
	}
	if reloaded.Templates["typesafe"].Style != StyleSystemOne || reloaded.Templates["openrouter"].DecisionPath != "/api/alpha/decisions" {
		t.Fatal("built-in decision providers missing")
	}
}

func TestDecisionPathValidation(t *testing.T) {
	for _, path := range []string{"https://evil.test/decide", "//evil.test/decide", "decide", "/decide?key=x", "/decide#frag"} {
		_, err := Parse([]byte(fmt.Sprintf("[providers.judge]\nbase_url = 'http://localhost:9999/v1'\ndecision_path = %q\n", path)))
		if err == nil {
			t.Errorf("accepted path %q", path)
		}
	}
}
