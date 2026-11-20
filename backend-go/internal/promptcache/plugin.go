package promptcache

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Plugin describes one provider's prompt-cache rules.
type Plugin interface {
	Name() string                // "openai", "anthropic"
	MaxBreakpoints() int         // markers a request may carry
	SupportsAPI(api string) bool // the provider api the plugin serves
	DefaultTTL() string          // TTL of an advanced profile that names none
	ValidateTTL(ttl string) error
	TTLOrder(ttl string) int // larger is longer; 0 for an unknown TTL
}

// ResponsesRewriter is implemented by plugins that rewrite the Responses body (openai).
type ResponsesRewriter interface {
	Plugin
	Rebuild(body json.RawMessage, plan Plan) (json.RawMessage, error)
}

// registry lists the plugins in lookup order.
var registry = []Plugin{openaiPlugin{}, anthropicPlugin{}}

// LookupPlugin returns the registered plugin with the given name.
func LookupPlugin(name string) (Plugin, bool) {
	for _, plugin := range registry {
		if plugin.Name() == name {
			return plugin, true
		}
	}
	return nil, false
}

// Plugins returns the registered plugins in registry order (a copy).
func Plugins() []Plugin {
	return append([]Plugin(nil), registry...)
}

// pluginForAPI returns the first registered plugin serving api.
func pluginForAPI(api string) (Plugin, bool) {
	for _, plugin := range registry {
		if plugin.SupportsAPI(api) {
			return plugin, true
		}
	}
	return nil, false
}

// pluginNames lists the registered plugin names for error messages.
func pluginNames() string {
	names := make([]string, len(registry))
	for index, plugin := range registry {
		names[index] = plugin.Name()
	}
	return strings.Join(names, ", ")
}

// ttlSet is a plugin's TTL vocabulary, shortest first.
type ttlSet []string

func (set ttlSet) validate(provider, ttl string) error {
	if set.order(ttl) == 0 {
		return fmt.Errorf("ttl %q is not valid for provider %s (use %s)", ttl, provider, strings.Join(set, " or "))
	}
	return nil
}

func (set ttlSet) order(ttl string) int {
	for index, known := range set {
		if known == ttl {
			return index + 1
		}
	}
	return 0
}
