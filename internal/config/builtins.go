package config

const (
	CustomOpenAI              = "custom_openai"
	CustomAnthropic           = "custom_anthropic"
	StyleSystemOne            = "systemone"
	StyleDecisions            = "decisions"
	StyleOpenAI               = "openai"
	StyleAnthropic            = "anthropic"
	StyleResponses            = "responses"
	ChatGPTCodexBaseURL       = "https://chatgpt.com/backend-api/codex"
	ChatGPTCodexSessionHeader = "session-id"
)

// IsCustomTemplatePlaceholder reports whether name is an endpoint-less
// placeholder resolved into a concrete template at instance creation.
func IsCustomTemplatePlaceholder(name string) bool {
	return name == CustomOpenAI || name == CustomAnthropic
}

// IsDecisionStyle identifies protocols that return typed answers rather than chat.
func IsDecisionStyle(style string) bool {
	return style == StyleSystemOne || style == StyleDecisions
}

// BuiltinTemplates returns the built-in provider templates keyed by name.
func BuiltinTemplates() map[string]Template {
	out := builtinTemplates()
	for name, t := range out {
		t.Name = name
		out[name] = t
	}
	return out
}

func builtinTemplates() map[string]Template {
	return map[string]Template{
		"openai": {
			BaseURL:   "https://api.openai.com/v1",
			APIKeyEnv: "OPENAI_API_KEY",
			Models:    []string{"gpt-4o", "gpt-4o-mini"},
		},
		"chatgpt": {
			BaseURL:       ChatGPTCodexBaseURL,
			Style:         StyleResponses,
			OAuth:         true,
			SessionHeader: ChatGPTCodexSessionHeader,
			Models: []string{
				"gpt-5.2-codex",
				"gpt-5.3-codex",
				"gpt-5.6",
				"gpt-5.6-luna",
				"gpt-5.6-sol",
				"gpt-5.6-terra",
				"gpt-6-astra",
				"gpt-6-luna",
				"gpt-6.1-sol",
			},
			ModelReasoningOptions: map[string][]string{
				"gpt-5.2-codex": {"low", "medium", "high", "xhigh"},
				"gpt-5.3-codex": {"low", "medium", "high", "xhigh"},
				"gpt-5.6":       {"none", "low", "medium", "high", "xhigh", "max"},
				"gpt-5.6-luna":  {"none", "low", "medium", "high", "xhigh", "max"},
				"gpt-5.6-sol":   {"none", "low", "medium", "high", "xhigh", "max"},
				"gpt-5.6-terra": {"none", "low", "medium", "high", "xhigh", "max"},
				"gpt-6-astra":   {"low", "medium", "high", "xhigh", "max"},
				"gpt-6-luna":    {"low", "medium", "high", "xhigh", "max"},
				"gpt-6.1-sol":   {"low", "medium", "high", "xhigh", "max"},
			},
		},
		"anthropic": {
			BaseURL:   "https://api.anthropic.com/v1",
			APIKeyEnv: "ANTHROPIC_API_KEY",
			Models:    []string{"claude-3-5-sonnet-latest", "claude-3-5-haiku-latest"},
		},
		"ollama": {
			BaseURL:   "http://localhost:11434/v1",
			APIKeyEnv: "",
			Models:    []string{"llama3.1"},
		},
		"groq": {
			BaseURL:   "https://api.groq.com/openai/v1",
			APIKeyEnv: "GROQ_API_KEY",
			Models:    []string{"llama-3.3-70b-versatile"},
		},
		"vllm": {
			BaseURL:   "http://localhost:8000/v1",
			APIKeyEnv: "VLLM_API_KEY",
			Models:    []string{"meta-llama/Meta-Llama-3-8B-Instruct"},
		},
		"lite_llm": {
			BaseURL:   "http://localhost:4000/v1",
			APIKeyEnv: "LITELLM_API_KEY",
			Models:    []string{"gpt-4o"},
		},
		"typesafe": {
			BaseURL:   "https://api.typesafe.ai/v1",
			APIKeyEnv: "TYPESAFE_API_KEY",
			Style:     StyleSystemOne,
			Models:    []string{"jev-latest"},
			Docs:      "https://docs.typesafe.ai/api/system-one",
		},
		"openrouter": {
			BaseURL:      "https://openrouter.ai/api/v1",
			DecisionPath: "/api/alpha/decisions",
			APIKeyEnv:    "OPENROUTER_API_KEY",
			Models:       []string{"openrouter/auto"},
			Docs:         "https://openrouter.ai/docs/api/reference/overview",
		},
		"deepseek": {
			BaseURL:   "https://api.deepseek.com",
			APIKeyEnv: "DEEPSEEK_API_KEY",
			Models:    []string{"deepseek-chat", "deepseek-reasoner", "deepseek-v4-pro", "deepseek-v4-flash"},
			ModelReasoningOptions: map[string][]string{
				"deepseek-v4-flash": {"low", "high", "max"},
				"deepseek-v4-pro":   {"high", "max"},
			},
			Docs: "https://api-docs.deepseek.com",
		},
		"gemini": {
			BaseURL:   "https://generativelanguage.googleapis.com/v1beta/openai",
			APIKeyEnv: "GEMINI_API_KEY",
			Models:    []string{"gemini-2.5-pro", "gemini-2.5-flash"},
			Docs:      "https://ai.google.dev/gemini-api/docs",
		},
		"mistral": {
			BaseURL:   "https://api.mistral.ai/v1",
			APIKeyEnv: "MISTRAL_API_KEY",
			Models:    []string{"mistral-large-latest", "mistral-small-latest"},
			Docs:      "https://docs.mistral.ai",
		},
		"kimi": {
			BaseURL:   "https://api.moonshot.ai/v1",
			APIKeyEnv: "MOONSHOT_API_KEY",
			Models:    []string{"kimi-latest", "kimi-k2"},
			Docs:      "https://platform.kimi.ai/docs/api/overview",
		},
		"zai": {
			BaseURL:   "https://api.z.ai/api/paas/v4",
			APIKeyEnv: "ZAI_API_KEY",
			Models:    []string{"glm-4.6", "glm-4.5", "glm-4.7", "glm-5.3", "glm-5.3-flash"},
			ModelReasoningOptions: map[string][]string{
				"glm-5.3":       {"low", "high", "max"},
				"glm-5.3-flash": {"low", "high", "max"},
			},
			Docs: "https://docs.z.ai/api-reference/introduction",
		},
		"opencode_zen": {
			BaseURL:   "https://opencode.ai/zen/v1",
			APIKeyEnv: "OPENCODE_API_KEY",
			Models:    []string{"claude-sonnet-4", "gpt-4o"},
			Docs:      "https://opencode.ai/docs/zen/",
		},
		"opencode_go": {
			BaseURL:   "https://opencode.ai/zen/go/v1",
			APIKeyEnv: "OPENCODE_API_KEY",
			Models: []string{
				"grok-4.7", "grok-4.6", "gpt-5.6-luna",
				"glm-5.3-flash", "glm-5.3", "glm-5.2", "glm-5.1",
				"kimi-k3", "kimi-k2.7-code", "kimi-k2.6", "longcat-2.0",
				"deepseek-v4.1-flash", "deepseek-v4-pro", "deepseek-v4-flash",
				"deepseek-v4-flash-vision-exp",
				"mimo-v2.6-flash", "mimo-v2.6-pro", "mimo-v2.5", "mimo-v2.5-pro",
				"minimax-m3", "minimax-m2.7", "minimax-m2.5",
				"muse-spark-1.3-contributor", "muse-spark-1.2-contributor",
				"qwen3.8-max", "qwen3.8-flash", "qwen3.7-max", "qwen3.7-plus", "qwen3.6-plus",
				"hy4-preview", "hy3",
			},
			SessionHeader: "x-opencode-session",
			IdentityHeaders: map[string]string{
				"X-Opencode-Client":  "cli",
				"X-Opencode-Project": "global",
			},
			ModelStyles: map[string]string{
				"grok-4.7":                   "responses",
				"grok-4.6":                   "responses",
				"gpt-5.6-luna":               "responses",
				"minimax-m3":                 "anthropic",
				"minimax-m2.7":               "anthropic",
				"minimax-m2.5":               "anthropic",
				"muse-spark-1.3-contributor": "responses",
				"muse-spark-1.2-contributor": "responses",
				"qwen3.8-max":                "anthropic",
				"qwen3.8-flash":              "anthropic",
				"qwen3.7-max":                "anthropic",
				"qwen3.7-plus":               "anthropic",
				"qwen3.6-plus":               "anthropic",
			},
			// Explicit empty slices mean the model has no documented reasoning_effort
			// vocabulary (distinct from absent metadata, which allows generic levels).
			ModelReasoningOptions: map[string][]string{
				"grok-4.7":                     {"low", "medium", "high", "xhigh"},
				"grok-4.6":                     {"low", "medium", "high", "xhigh"},
				"gpt-5.6-luna":                 {"none", "low", "medium", "high", "xhigh", "max"},
				"glm-5.3-flash":                {"low", "high", "max"},
				"glm-5.3":                      {"low", "high", "max"},
				"glm-5.2":                      {"high", "max"},
				"glm-5.1":                      {},
				"kimi-k3":                      {"max"},
				"kimi-k2.7-code":               {},
				"kimi-k2.6":                    {},
				"longcat-2.0":                  {},
				"deepseek-v4.1-flash":          {"low", "high", "max"},
				"deepseek-v4-pro":              {"high", "max"},
				"deepseek-v4-flash":            {"low", "high", "max"},
				"deepseek-v4-flash-vision-exp": {"low", "high", "max"},
				"mimo-v2.6-flash":              {},
				"mimo-v2.6-pro":                {},
				"mimo-v2.5":                    {},
				"mimo-v2.5-pro":                {},
				"minimax-m3":                   {},
				"minimax-m2.7":                 {},
				"minimax-m2.5":                 {},
				"muse-spark-1.3-contributor":   {"minimal", "low", "medium", "high", "xhigh"},
				"muse-spark-1.2-contributor":   {"minimal", "low", "medium", "high", "xhigh"},
				"qwen3.8-max":                  {"low", "medium", "xhigh"},
				"qwen3.8-flash":                {"low", "medium", "xhigh"},
				"qwen3.7-max":                  {},
				"qwen3.7-plus":                 {},
				"qwen3.6-plus":                 {},
				"hy4-preview":                  {"none", "high"},
				"hy3":                          {"none", "low", "high"},
			},
			Docs: "https://opencode.ai/docs/go/",
		},
		"commandcode": {
			BaseURL:   "https://api.commandcode.ai/provider/v1",
			APIKeyEnv: "COMMANDCODE_API_KEY",
			Models:    []string{"claude-sonnet-5", "gpt-5.6-sol", "deepseek/deepseek-v4-pro", "deepseek/deepseek-v4-flash"},
			ModelReasoningOptions: map[string][]string{
				"deepseek/deepseek-v4-flash": {"low", "high", "max"},
				"deepseek/deepseek-v4-pro":   {"high", "max"},
			},
			Docs: "https://commandcode.ai/docs/provider",
		},
		"custom_openai": {
			Models: []string{"my-model"},
		},
		"custom_anthropic": {
			Style:  "anthropic",
			Models: []string{"claude-sonnet-4"},
		},
	}
}
