package anthropicadapter

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
)

// embeddedRefusedKeys have no meaning when jad serves the adapter in process: there is
// no listener, so no address and no caller token. They were keys of the removed standalone
// command's config file; they stay refused by name so an old config copied into a model
// file says why instead of reporting an unknown field.
var embeddedRefusedKeys = []string{"listen", "caller_token_env"}

// movedKeys are top-level keys whose setting moved out of the anthropic object. They are
// refused by name with where it went, so an old model file says what to do instead of
// reporting an unknown field.
var movedKeys = []struct{ name, hint string }{
	{"cache", "anthropic.cache moved to cache profiles: create a cache profile in catalogs.cache (e.g. G/cache/anthropic-5m.json) and reference it with cache_profile in model.json (or set \"cache_profile\": \"standard\" for automatic caching), then delete anthropic.cache"},
}

// removedUpstreamKeys are the upstream keys of the Claude subscription sign-in, which was
// removed. They are refused by name: dropping them quietly would send the request with the
// caller's credential instead of the signed-in account the key promised.
var removedUpstreamKeys = []struct{ name, hint string }{
	{"credential_file", "signing in with a Claude subscription is no longer supported; use an Anthropic API key (api_key_env in the model file) and delete the key"},
	{"expiry_margin_ms", "it only applied to upstream.credential_file, which was removed; delete the key"},
}

// ParseEmbeddedConfig reads the anthropic object of a model file, for a model jad serves
// through the adapter in its own process. The object takes the keys of the config file of
// the removed standalone command, except listen and caller_token_env (refused: nothing listens) and
// upstream.base_url, which is the model file's base_url. Absent or null means the
// defaults. An empty baseURL keeps the default upstream.
func ParseEmbeddedConfig(raw json.RawMessage, baseURL string) (*Config, error) {
	config := DefaultConfig()
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) > 0 && string(trimmed) != "null" {
		var keys map[string]json.RawMessage
		if err := json.Unmarshal(trimmed, &keys); err != nil || keys == nil {
			return nil, errors.New("must be a JSON object")
		}
		for _, name := range embeddedRefusedKeys {
			if _, ok := keys[name]; ok {
				return nil, fmt.Errorf("%s is not used: jad runs the adapter in process, with no listener", name)
			}
		}
		if upstream, ok := keys["upstream"]; ok {
			var upstreamKeys map[string]json.RawMessage
			if json.Unmarshal(upstream, &upstreamKeys) == nil {
				if _, ok := upstreamKeys["base_url"]; ok {
					return nil, errors.New("upstream.base_url is not used: set base_url in the model file")
				}
				for _, removed := range removedUpstreamKeys {
					if _, ok := upstreamKeys[removed.name]; ok {
						return nil, fmt.Errorf("upstream.%s was removed: %s", removed.name, removed.hint)
					}
				}
			}
		}
		for _, moved := range movedKeys {
			if _, ok := keys[moved.name]; ok {
				return nil, fmt.Errorf("%s was removed: %s", moved.name, moved.hint)
			}
		}
		if err := decodeConfig(trimmed, &config); err != nil {
			return nil, err
		}
	}
	if baseURL != "" {
		config.Upstream.BaseURL = baseURL
	}
	if err := config.finish(); err != nil {
		return nil, err
	}
	return &config, nil
}
