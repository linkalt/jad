package execenv

import (
	"bytes"
	"encoding/json"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

// RedactedPlaceholder is the replacement string written for redacted secret values.
const RedactedPlaceholder = "<redacted>"

const minSubstringSecretLen = 8

var sensitiveQueryPattern = regexp.MustCompile(`(?i)(?:key|token|secret|signature|sig|password|passwd|auth|credential)`)

// Redactor applies the P13 redaction rules to manifest and snapshot data:
//   - "env" and "headers" maps keep keys and replace every value with "<redacted>".
//   - "env_file" paths and "api_key_env" names are preserved.
//   - URLs strip userinfo and mask sensitive query parameter values.
//   - Any string matching a resolved secret value is replaced with "<redacted>".
type Redactor struct {
	secrets []string
}

// NewRedactor builds a Redactor that redacts env/headers maps, credential-bearing URLs,
// and the supplied non-empty secret values.
func NewRedactor(secrets ...string) *Redactor {
	if len(secrets) == 0 {
		return &Redactor{}
	}
	seen := make(map[string]struct{}, len(secrets))
	clean := make([]string, 0, len(secrets))
	for _, s := range secrets {
		if s == "" {
			continue
		}
		if _, dup := seen[s]; dup {
			continue
		}
		seen[s] = struct{}{}
		clean = append(clean, s)
	}
	slices.SortFunc(clean, func(a, b string) int {
		if len(a) != len(b) {
			return len(b) - len(a)
		}
		return strings.Compare(a, b)
	})
	return &Redactor{secrets: clean}
}

// String redacts credential-bearing URLs and known secret values in s.
func (r *Redactor) String(s string) string {
	if s == "" {
		return s
	}
	s = redactURLString(s)
	if r == nil || len(r.secrets) == 0 {
		return s
	}
	for _, secret := range r.secrets {
		if s == secret {
			return RedactedPlaceholder
		}
	}
	for _, secret := range r.secrets {
		if len(secret) >= minSubstringSecretLen && strings.Contains(s, secret) {
			s = strings.ReplaceAll(s, secret, RedactedPlaceholder)
		}
	}
	return s
}

// Value redacts an arbitrary Go value (struct, map, slice, string, or json.RawMessage)
// using JSON traversal and returns the redacted value tree.
func (r *Redactor) Value(v any) (any, error) {
	if v == nil {
		return nil, nil
	}
	if s, ok := v.(string); ok {
		return r.String(s), nil
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	decoded, err := decodeJSONUseNumber(raw)
	if err != nil {
		return nil, err
	}
	return r.redactAny(decoded, true), nil
}

// JSON decodes raw JSON and applies full P13 redaction (env/headers maps, URLs, and
// resolved secret values).
func (r *Redactor) JSON(raw []byte) ([]byte, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return raw, nil
	}
	decoded, err := decodeJSONUseNumber(raw)
	if err != nil {
		return nil, err
	}
	return json.Marshal(r.redactAny(decoded, true))
}

// ScrubJSONSecrets decodes raw JSON and redacts credential-bearing URLs and resolved
// secret values without treating "env" or "headers" keys as config maps (safe for JSON
// Schema documents such as tool definitions).
func (r *Redactor) ScrubJSONSecrets(raw []byte) ([]byte, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return raw, nil
	}
	decoded, err := decodeJSONUseNumber(raw)
	if err != nil {
		return nil, err
	}
	return json.Marshal(r.redactAny(decoded, false))
}

// ScrubText redacts known secret values in plain text without rewriting normal prose or
// non-secret URLs.
func (r *Redactor) ScrubText(raw []byte) []byte {
	if r == nil || len(r.secrets) == 0 || len(raw) == 0 {
		return raw
	}
	s := string(raw)
	for _, secret := range r.secrets {
		if s == secret {
			return []byte(RedactedPlaceholder)
		}
	}
	changed := false
	for _, secret := range r.secrets {
		if len(secret) >= minSubstringSecretLen && strings.Contains(s, secret) {
			s = strings.ReplaceAll(s, secret, RedactedPlaceholder)
			changed = true
		}
	}
	if !changed {
		return raw
	}
	return []byte(s)
}

func (r *Redactor) redactAny(val any, redactConfigMaps bool) any {
	switch x := val.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, v := range x {
			if redactConfigMaps && (strings.EqualFold(k, "env") || strings.EqualFold(k, "headers")) {
				if m, ok := v.(map[string]any); ok {
					redacted := make(map[string]any, len(m))
					for mk := range m {
						redacted[mk] = RedactedPlaceholder
					}
					out[k] = redacted
					continue
				}
			}
			out[k] = r.redactAny(v, redactConfigMaps)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, elem := range x {
			out[i] = r.redactAny(elem, redactConfigMaps)
		}
		return out
	case string:
		return r.String(x)
	default:
		return val
	}
}

func decodeJSONUseNumber(raw []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var decoded any
	if err := dec.Decode(&decoded); err != nil {
		return nil, err
	}
	return decoded, nil
}

func redactURLString(raw string) string {
	if !strings.Contains(raw, "://") {
		return raw
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return raw
	}
	changed := false
	if parsed.User != nil {
		parsed.User = nil
		changed = true
	}
	if parsed.RawQuery != "" {
		parts := strings.Split(parsed.RawQuery, "&")
		queryChanged := false
		for i, part := range parts {
			name, _, hasValue := strings.Cut(part, "=")
			if !hasValue {
				continue
			}
			if decoded, err := url.QueryUnescape(name); err == nil {
				name = decoded
			}
			if sensitiveQueryPattern.MatchString(name) {
				parts[i] = part[:strings.IndexByte(part, '=')+1] + RedactedPlaceholder
				queryChanged = true
			}
		}
		if queryChanged {
			parsed.RawQuery = strings.Join(parts, "&")
			changed = true
		}
	}
	if !changed {
		return raw
	}
	return parsed.String()
}
