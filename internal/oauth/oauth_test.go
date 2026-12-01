package oauth

import (
	"strings"
	"testing"
)

func TestVerifiedConstants(t *testing.T) {
	if Issuer != "https://auth.openai.com" {
		t.Errorf("Issuer = %q", Issuer)
	}
	if ClientID != "app_EMoamEEZ73f0CkXaXp7hrann" {
		t.Errorf("ClientID = %q", ClientID)
	}
	if TokenPath != "/oauth/token" {
		t.Errorf("TokenPath = %q", TokenPath)
	}
	if DefaultExpiresIn != 3600 {
		t.Errorf("DefaultExpiresIn = %d", DefaultExpiresIn)
	}
}

func TestConfigWithDefaults(t *testing.T) {
	c := Config{}.WithDefaults()
	if c.Issuer != Issuer || c.ClientID != ClientID || c.UserAgent == "" {
		t.Errorf("WithDefaults did not fill all fields: %+v", c)
	}
	c2 := Config{Issuer: "https://example.test", UserAgent: "custom"}.WithDefaults()
	if c2.Issuer != "https://example.test" || c2.UserAgent != "custom" || c2.ClientID != ClientID {
		t.Errorf("WithDefaults unexpected result: %+v", c2)
	}
}

func testVerifier() string { return strings.Repeat("v", 43) }

func TestValidateVerifier(t *testing.T) {
	valid := strings.Repeat("a", 43)
	if err := ValidateVerifier(valid); err != nil {
		t.Errorf("ValidateVerifier(%q) = %v, want nil", valid, err)
	}
	for _, tc := range []string{
		"",
		"too-short-verifier",
		strings.Repeat("a", 42),
		strings.Repeat("a", 129),
		valid + "!",
		valid + "+",
	} {
		if err := ValidateVerifier(tc); err == nil {
			t.Errorf("ValidateVerifier(%q) = nil, want error", tc)
		}
	}
}
