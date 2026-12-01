// Package oauth implements the ChatGPT Plus device-code OAuth protocol:
// device authorization, token exchange/refresh, JWT account-ID extraction,
// lifecycle generation fencing, and redacted errors.
package oauth

import "strings"

const (
	Issuer           = "https://auth.openai.com"
	ClientID         = "app_EMoamEEZ73f0CkXaXp7hrann"
	TokenPath        = "/oauth/token"
	DefaultExpiresIn = 3600
	Originator       = "opencode"

	verifierChars = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-._~"
)

// Config pins the protocol endpoints and identifiers for one OAuth flow.
// The zero value falls back to defaults via WithDefaults.
type Config struct {
	Issuer    string
	ClientID  string
	UserAgent string
}

// WithDefaults returns a copy of c with empty fields filled in.
func (c Config) WithDefaults() Config {
	if c.Issuer == "" {
		c.Issuer = Issuer
	}
	if c.ClientID == "" {
		c.ClientID = ClientID
	}
	if c.UserAgent == "" {
		c.UserAgent = "shimmer-llmgateway/oauth"
	}
	return c
}

// ValidateVerifier checks that v is a valid RFC 7636 code verifier (43-128 unreserved chars).
func ValidateVerifier(v string) error {
	if len(v) < 43 || len(v) > 128 {
		return errf("pkce", ErrInvalidVerifier, "verifier must be 43-128 characters")
	}
	for i := 0; i < len(v); i++ {
		if !strings.ContainsRune(verifierChars, rune(v[i])) {
			return errf("pkce", ErrInvalidVerifier, "verifier contains a character outside the RFC 7636 alphabet")
		}
	}
	return nil
}
