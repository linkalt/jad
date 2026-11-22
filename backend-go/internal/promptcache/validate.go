package promptcache

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
)

// Every bounds for last_turn and last_step.
const (
	minEvery = 1
	maxEvery = 100
)

var profileKeys = map[string]bool{
	"schema_version": true, "description": true, "mode": true,
	"provider": true, "ttl": true, "breakpoints": true,
}

// slotOrder lists the slots in prefix order (BP1..BP4).
var slotOrder = [...]SlotName{SlotSystem, SlotCompaction, SlotLastTurn, SlotLastStep}

// slot returns a pointer to the named slot of b.
func (b *Breakpoints) slot(name SlotName) *Breakpoint {
	switch name {
	case SlotSystem:
		return &b.System
	case SlotCompaction:
		return &b.Compaction
	case SlotLastTurn:
		return &b.LastTurn
	default:
		return &b.LastStep
	}
}

// hasEvery reports whether the slot accepts an "every" stride.
func hasEvery(name SlotName) bool { return name == SlotLastTurn || name == SlotLastStep }

// ParseProfile parses and validates the cache profile file at path. The profile's name is the
// file stem. Errors name the path.
func ParseProfile(path string, data []byte) (Profile, error) {
	profile, err := parseProfile(filepath.Base(path), data)
	if err != nil {
		return Profile{}, fmt.Errorf("%s: %w", path, err)
	}
	return profile, nil
}

func parseProfile(base string, data []byte) (Profile, error) {
	name := strings.TrimSuffix(base, filepath.Ext(base))
	if ReservedName(name) {
		return Profile{}, fmt.Errorf("%q is a built-in cache profile name; a file cannot use it", name)
	}
	fields, err := decodeObjectStrict(data, "cache profile", func(key string) bool { return profileKeys[key] })
	if err != nil {
		return Profile{}, err
	}
	if raw, ok := fields["schema_version"]; ok {
		var version int
		if json.Unmarshal(raw, &version) != nil || version != 1 {
			return Profile{}, errors.New("schema_version must be 1")
		}
	}
	if raw, ok := fields["description"]; ok {
		if _, err := decodeString(raw, "description"); err != nil {
			return Profile{}, err
		}
	}
	rawMode, ok := fields["mode"]
	if !ok {
		return Profile{}, errors.New("mode is required (disabled, standard or advanced)")
	}
	mode, err := decodeString(rawMode, "mode")
	if err != nil {
		return Profile{}, err
	}
	profile := Profile{Name: name, Mode: Mode(mode)}
	switch profile.Mode {
	case ModeDisabled:
		for _, key := range []string{"provider", "ttl", "breakpoints"} {
			if _, ok := fields[key]; ok {
				return Profile{}, fmt.Errorf("%s is not valid in mode disabled (use mode standard or advanced)", key)
			}
		}
		return profile, nil
	case ModeStandard:
		if _, ok := fields["breakpoints"]; ok {
			return Profile{}, errors.New("breakpoints is only valid in mode advanced")
		}
		return parseStandard(profile, fields)
	case ModeAdvanced:
		return parseAdvanced(profile, fields)
	}
	return Profile{}, fmt.Errorf("mode %q is not valid (use disabled, standard or advanced)", mode)
}

func parseStandard(profile Profile, fields map[string]json.RawMessage) (Profile, error) {
	var plugin Plugin
	if raw, ok := fields["provider"]; ok {
		var err error
		if plugin, err = decodeProvider(raw); err != nil {
			return Profile{}, err
		}
		profile.Provider = plugin.Name()
	}
	raw, ok := fields["ttl"]
	if !ok {
		return profile, nil
	}
	ttl, err := decodeString(raw, "ttl")
	if err != nil {
		return Profile{}, err
	}
	if plugin != nil {
		if err := plugin.ValidateTTL(ttl); err != nil {
			return Profile{}, err
		}
	} else if !knownTTL(ttl) {
		// Without a provider the api decides which TTLs apply (ValidateForModel); a TTL
		// no plugin knows can never be valid.
		return Profile{}, fmt.Errorf("ttl %q is not valid for any provider (%s)", ttl, allTTLs())
	}
	profile.TTL = ttl
	return profile, nil
}

func parseAdvanced(profile Profile, fields map[string]json.RawMessage) (Profile, error) {
	raw, ok := fields["provider"]
	if !ok {
		return Profile{}, fmt.Errorf("provider is required in mode advanced (%s)", pluginNames())
	}
	plugin, err := decodeProvider(raw)
	if err != nil {
		return Profile{}, err
	}
	profile.Provider = plugin.Name()
	profile.TTL = plugin.DefaultTTL()
	if raw, ok := fields["ttl"]; ok {
		if profile.TTL, err = decodeString(raw, "ttl"); err != nil {
			return Profile{}, err
		}
		if err := plugin.ValidateTTL(profile.TTL); err != nil {
			return Profile{}, err
		}
	}
	var slots map[string]json.RawMessage
	if raw, ok := fields["breakpoints"]; ok {
		if slots, err = decodeObjectStrict(raw, "breakpoints", isSlotName); err != nil {
			return Profile{}, err
		}
	}
	for _, name := range slotOrder {
		bp, err := parseSlot(plugin, name, slots[string(name)], profile.TTL)
		if err != nil {
			return Profile{}, fmt.Errorf("breakpoints.%s: %w", name, err)
		}
		*profile.Breakpoints.slot(name) = bp
	}
	if !profile.Breakpoints.LastStep.Enabled {
		// Disabling last_step (BP4) also disables last_turn (BP3) and enables global
		// implicit caching alongside any remaining explicit breakpoints.
		profile.Breakpoints.LastTurn = Breakpoint{}
	}
	anyEnabled := false
	for _, name := range slotOrder {
		anyEnabled = anyEnabled || profile.Breakpoints.slot(name).Enabled
	}
	if !anyEnabled {
		return Profile{}, errors.New("all breakpoints are disabled (use mode disabled or standard)")
	}
	if err := checkMonotonicTTL(plugin, profile.Breakpoints, profile.TTL); err != nil {
		return Profile{}, err
	}
	return profile, nil
}

func isSlotName(key string) bool {
	for _, name := range slotOrder {
		if key == string(name) {
			return true
		}
	}
	return false
}

// parseSlot resolves one slot; raw is nil when the slot is absent (enabled with defaults).
func parseSlot(plugin Plugin, name SlotName, raw json.RawMessage, profileTTL string) (Breakpoint, error) {
	bp := Breakpoint{Enabled: true, TTL: profileTTL}
	if hasEvery(name) {
		bp.Every = minEvery
	}
	if raw == nil {
		return bp, nil
	}
	fields, err := decodeObjectStrict(raw, "breakpoint", func(key string) bool {
		return key == "enabled" || key == "ttl" || (key == "every" && hasEvery(name))
	})
	if err != nil {
		return Breakpoint{}, err
	}
	if raw, ok := fields["enabled"]; ok {
		if json.Unmarshal(raw, &bp.Enabled) != nil || string(raw) == "null" {
			return Breakpoint{}, errors.New("enabled must be a boolean")
		}
	}
	if raw, ok := fields["ttl"]; ok {
		if bp.TTL, err = decodeString(raw, "ttl"); err != nil {
			return Breakpoint{}, err
		}
		if err := plugin.ValidateTTL(bp.TTL); err != nil {
			return Breakpoint{}, err
		}
	}
	if raw, ok := fields["every"]; ok {
		if json.Unmarshal(raw, &bp.Every) != nil || string(raw) == "null" || bp.Every < minEvery || bp.Every > maxEvery {
			return Breakpoint{}, fmt.Errorf("every must be an integer %d..%d", minEvery, maxEvery)
		}
	}
	if !bp.Enabled {
		return Breakpoint{}, nil
	}
	return bp, nil
}

// checkMonotonicTTL refuses an enabled slot whose TTL is longer than an earlier enabled slot's:
// a provider expects longer TTLs earlier in the prefix. When both last_turn and last_step are
// enabled, their TTLs must match because last_step promotes to last_turn on turn completion.
// When last_step is disabled, global implicit caching trails at the end of the request with
// profileTTL, so profileTTL cannot be longer than an earlier enabled slot's TTL.
func checkMonotonicTTL(plugin Plugin, breakpoints Breakpoints, profileTTL string) error {
	var prevName SlotName
	prevTTL := ""
	for _, name := range slotOrder {
		bp := *breakpoints.slot(name)
		if !bp.Enabled {
			continue
		}
		if prevTTL != "" && plugin.TTLOrder(bp.TTL) > plugin.TTLOrder(prevTTL) {
			return fmt.Errorf("breakpoints.%s.ttl %q is longer than breakpoints.%s.ttl %q: an earlier breakpoint needs a TTL at least as long as a later one",
				name, bp.TTL, prevName, prevTTL)
		}
		prevName, prevTTL = name, bp.TTL
	}
	if breakpoints.LastTurn.Enabled && breakpoints.LastStep.Enabled && breakpoints.LastTurn.TTL != breakpoints.LastStep.TTL {
		return fmt.Errorf("breakpoints.last_turn.ttl %q and breakpoints.last_step.ttl %q must match when both are enabled: last_step promotes to last_turn on turn completion",
			breakpoints.LastTurn.TTL, breakpoints.LastStep.TTL)
	}
	if !breakpoints.LastStep.Enabled && prevTTL != "" && plugin.TTLOrder(profileTTL) > plugin.TTLOrder(prevTTL) {
		return fmt.Errorf("ttl %q (used by global implicit caching when last_step is disabled) is longer than breakpoints.%s.ttl %q: an earlier breakpoint needs a TTL at least as long as a later one",
			profileTTL, prevName, prevTTL)
	}
	return nil
}

func decodeProvider(raw json.RawMessage) (Plugin, error) {
	name, err := decodeString(raw, "provider")
	if err != nil {
		return nil, err
	}
	plugin, ok := LookupPlugin(name)
	if !ok {
		return nil, fmt.Errorf("provider %q is not known (use %s)", name, pluginNames())
	}
	return plugin, nil
}

// decodeObjectStrict decodes a JSON object and refuses keys allowed rejects.
func decodeObjectStrict(data []byte, what string, allowed func(string) bool) (map[string]json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil || fields == nil {
		if err != nil {
			var syntax *json.SyntaxError
			if errors.As(err, &syntax) {
				return nil, fmt.Errorf("%s is not valid JSON: %w", what, err)
			}
		}
		return nil, fmt.Errorf("%s must be a JSON object", what)
	}
	var unknown []string
	for key := range fields {
		if !allowed(key) {
			unknown = append(unknown, fmt.Sprintf("%q", key))
		}
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		return nil, fmt.Errorf("%s has unknown field %s", what, strings.Join(unknown, ", "))
	}
	return fields, nil
}

func decodeString(raw json.RawMessage, field string) (string, error) {
	var value string
	if json.Unmarshal(raw, &value) != nil || string(raw) == "null" {
		return "", fmt.Errorf("%s must be a string", field)
	}
	return value, nil
}

func knownTTL(ttl string) bool {
	for _, plugin := range registry {
		if plugin.TTLOrder(ttl) > 0 {
			return true
		}
	}
	return false
}

func allTTLs() string {
	parts := make([]string, len(registry))
	for index, plugin := range registry {
		parts[index] = plugin.Name() + ": " + strings.Join(pluginTTLs(plugin), " or ")
	}
	return strings.Join(parts, "; ")
}

// pluginTTLs returns the TTL vocabulary of a registered plugin.
func pluginTTLs(plugin Plugin) []string {
	if lister, ok := plugin.(interface{ ttls() ttlSet }); ok {
		return lister.ttls()
	}
	return nil
}

// ValidateForModel checks profile p against a model of the given api. rawPromptCacheOptions
// reports a hand-written request.prompt_cache_options, rawAnthropicCacheControl a hand-written
// Anthropic extra_body.cache_control. It does no I/O.
func ValidateForModel(p Profile, api string, rawPromptCacheOptions, rawAnthropicCacheControl bool) error {
	return ValidateModel(p, ModelCheck{API: api, RawPromptCacheOptions: rawPromptCacheOptions, RawAnthropicCacheControl: rawAnthropicCacheControl})
}

// ModelCheck is what ValidateModel knows of one model.
type ModelCheck struct {
	API string
	// RawPromptCacheOptions: the model's request sets a non-null prompt_cache_options.
	RawPromptCacheOptions bool
	// RawAnthropicCacheControl: the anthropic settings send their own extra_body.cache_control.
	RawAnthropicCacheControl bool
	// RawResponsesCacheControl: a Responses model's request sets a non-null cache_control
	// (OpenRouter's automatic caching), which an enabled profile would combine with.
	RawResponsesCacheControl bool
	// OpenRouter: the model talks to OpenRouter (IsOpenRouterTarget).
	OpenRouter bool
}

// ValidateModel is ValidateForModel with the Responses request.cache_control and the
// OpenRouter target known.
func ValidateModel(p Profile, check ModelCheck) error {
	api := check.API
	if p.Mode == "" || p.Mode == ModeDisabled {
		return nil
	}
	if check.RawPromptCacheOptions {
		return errors.New(`request.prompt_cache_options is set; the cache profile would manage it: set "cache_profile": "disabled" to manage it by hand`)
	}
	if check.RawResponsesCacheControl && api == APIResponses {
		return errors.New(`request.cache_control is set; the cache profile would combine with it: set "cache_profile": "disabled" to keep it`)
	}
	if check.RawAnthropicCacheControl {
		return errors.New(`anthropic extra_body.cache_control is set; set "cache_profile": "disabled" to keep it`)
	}
	switch api {
	case APIResponses, APIAnthropicMessages, APIChatCompletions:
	case APIGeminiInteractions:
		return implicitOnlyError(p, api)
	default:
		return fmt.Errorf("cache profile %q: api %q is not known", p.Name, api)
	}
	if p.Provider != "" {
		plugin, ok := LookupPlugin(p.Provider)
		if !ok {
			return fmt.Errorf("cache profile %q: provider %q is not known", p.Name, p.Provider)
		}
		if !plugin.SupportsAPI(api) {
			return fmt.Errorf("cache profile %q is for provider %s, which does not serve api %s", p.Name, p.Provider, api)
		}
	}
	switch p.Mode {
	case ModeAdvanced:
		if api == APIChatCompletions {
			return fmt.Errorf("cache profile %q: mode advanced is not supported for api %s", p.Name, api)
		}
	case ModeStandard:
		if check.OpenRouter && api == APIResponses && p.TTL != "" {
			return errOpenRouterStandardTTL(p.Name)
		}
		if p.Provider != "" || p.TTL == "" {
			return nil
		}
		plugin, ok := pluginForAPI(api)
		if !ok {
			return fmt.Errorf("cache profile %q: ttl has no meaning for api %s", p.Name, api)
		}
		if err := plugin.ValidateTTL(p.TTL); err != nil {
			return fmt.Errorf("cache profile %q for api %s: %w", p.Name, api, err)
		}
	default:
		return fmt.Errorf("cache profile %q: mode %q is not valid", p.Name, p.Mode)
	}
	return nil
}

// implicitOnlyError reports why p cannot serve an api whose provider caches implicitly and
// takes no cache directives: only the unqualified standard profile is accepted.
func implicitOnlyError(p Profile, api string) error {
	switch {
	case p.Mode != ModeStandard:
		return fmt.Errorf("cache profile %q: mode %s is not supported for api %s, which caches implicitly: use \"standard\" or \"disabled\"", p.Name, p.Mode, api)
	case p.Provider != "":
		return fmt.Errorf("cache profile %q: provider %q is not supported for api %s, which caches implicitly: use \"standard\" or \"disabled\"", p.Name, p.Provider, api)
	case p.TTL != "":
		return fmt.Errorf("cache profile %q: ttl has no meaning for api %s, which caches implicitly: use \"standard\" or \"disabled\"", p.Name, api)
	}
	return nil
}
