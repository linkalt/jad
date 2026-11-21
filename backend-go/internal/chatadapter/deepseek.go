package chatadapter

import (
	"net/url"
	"strings"
	"unicode/utf8"
)

// DeepSeekAPIKeyEnv is the api_key_env default of a chat_completions model whose base_url
// is DeepSeek's official API (IsDeepSeekOrigin).
const DeepSeekAPIKeyEnv = "DEEPSEEK_API_KEY"

// deepSeekHost is the host of DeepSeek's official API.
const deepSeekHost = "api.deepseek.com"

// IsDeepSeekOrigin reports whether baseURL is DeepSeek's official API: an https URL whose
// authority is exactly api.deepseek.com or api.deepseek.com:443 (ASCII letters in any
// case; non-ASCII text, other ports and other authority spellings never match), with no
// userinfo; the path (/, /v1, /beta, ...) does not matter. Provider labels, other hosts, proxies and the host
// name appearing elsewhere in the URL do not count: the defaults it selects (the
// max_tokens field and the DEEPSEEK_API_KEY credential) are for that endpoint only.
func IsDeepSeekOrigin(baseURL string) bool {
	parsed, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil || parsed.Scheme != "https" || parsed.User != nil {
		return false
	}
	// EqualFold folds Unicode (e.g. the Kelvin sign to k); with ASCII-only input it is an
	// ASCII case-insensitive comparison of the whole authority.
	for i := 0; i < len(parsed.Host); i++ {
		if parsed.Host[i] >= utf8.RuneSelf {
			return false
		}
	}
	return strings.EqualFold(parsed.Host, deepSeekHost) || strings.EqualFold(parsed.Host, deepSeekHost+":443")
}

// APIKeyEnvDefault returns the api_key_env default the chat_completions protocol sets for
// baseURL: DEEPSEEK_API_KEY for DeepSeek's official API, empty (the core default) otherwise.
func APIKeyEnvDefault(baseURL string) string {
	if IsDeepSeekOrigin(baseURL) {
		return DeepSeekAPIKeyEnv
	}
	return ""
}

// Limits DeepSeek documents for the Chat Completions request (create-chat-completion).
const (
	// DeepSeekMaxUserIDBytes bounds user_id; its characters are ASCII letters, digits, _ and -.
	DeepSeekMaxUserIDBytes = 512
	// DeepSeekMaxImageURLChars bounds the URL of an image part that is not a data URL.
	DeepSeekMaxImageURLChars = 8192
)
