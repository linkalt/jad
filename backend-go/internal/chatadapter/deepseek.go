package chatadapter

import (
	"net/url"
	"strings"
)

// DeepSeekAPIKeyEnv is the api_key_env default of a chat_completions model whose base_url
// is DeepSeek's official API (IsDeepSeekOrigin).
const DeepSeekAPIKeyEnv = "DEEPSEEK_API_KEY"

// deepSeekHost is the host of DeepSeek's official API.
const deepSeekHost = "api.deepseek.com"

// IsDeepSeekOrigin reports whether baseURL is DeepSeek's official API: an https URL whose
// host is api.deepseek.com (any case) on the default port, with no userinfo; the path
// (/, /v1, /beta, ...) does not matter. Provider labels, other hosts, proxies and the host
// name appearing elsewhere in the URL do not count: the defaults it selects (the
// max_tokens field and the DEEPSEEK_API_KEY credential) are for that endpoint only.
func IsDeepSeekOrigin(baseURL string) bool {
	parsed, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil || parsed.Scheme != "https" || parsed.User != nil {
		return false
	}
	if port := parsed.Port(); port != "" && port != "443" {
		return false
	}
	return strings.EqualFold(parsed.Hostname(), deepSeekHost)
}

// APIKeyEnvDefault returns the api_key_env default the chat_completions protocol sets for
// baseURL: DEEPSEEK_API_KEY for DeepSeek's official API, empty (the core default) otherwise.
func APIKeyEnvDefault(baseURL string) string {
	if IsDeepSeekOrigin(baseURL) {
		return DeepSeekAPIKeyEnv
	}
	return ""
}
