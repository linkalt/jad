// Package promptcache is the Cache Manager: it turns a cache profile and a passive request
// layout into provider prompt-cache settings. It sits between the session core, which builds
// clean Responses bodies, and the HTTP client. It imports the standard library only.
package promptcache

// Mode is the behaviour a cache profile selects.
type Mode string

const (
	ModeDisabled Mode = "disabled"
	ModeStandard Mode = "standard"
	ModeAdvanced Mode = "advanced"
)

// Built-in profile names. A profile file with either stem is refused.
const (
	BuiltinStandard = "standard"
	BuiltinDisabled = "disabled"
)

// API values. They equal providerprotocol.Responses, AnthropicMessages, ChatCompletions and
// GeminiInteractions;
// promptcache does not import providerprotocol, so a test in internal/app pins them.
const (
	APIResponses         = "responses"
	APIAnthropicMessages = "anthropic_messages"
	APIChatCompletions   = "chat_completions"
	// APIGeminiInteractions has implicit caching only: no cache_control or cache resource is
	// sent, so only the unqualified standard profile (or none) is accepted.
	APIGeminiInteractions = "gemini_interactions"
)

// SlotName names one of the four breakpoint slots of an advanced profile.
type SlotName string

const (
	SlotSystem     SlotName = "system"           // BP1
	SlotCompaction SlotName = "compaction_cache" // BP2
	SlotLastTurn   SlotName = "last_turn"        // BP3
	SlotLastStep   SlotName = "last_step"        // BP4
)

// Breakpoint is one resolved slot. For an advanced profile every field is final: TTL is the
// slot's own or the profile's (never empty when Enabled), Every is 1..100 for last_turn and
// last_step and 0 for the other two. A disabled slot is the zero value.
type Breakpoint struct {
	Enabled bool   `json:"enabled"`
	TTL     string `json:"ttl,omitempty"`
	Every   int    `json:"every,omitempty"`
}

// Breakpoints holds the four slots in prefix order.
type Breakpoints struct {
	System     Breakpoint `json:"system"`
	Compaction Breakpoint `json:"compaction_cache"`
	LastTurn   Breakpoint `json:"last_turn"`
	LastStep   Breakpoint `json:"last_step"`
}

// Profile is a resolved, validated cache profile. It is comparable by value. The zero value
// (Mode "") means "no cache management" and behaves as disabled: a Model built without the
// model loader (a test fixture) keeps its request bodies unchanged.
type Profile struct {
	Name        string      `json:"name"`
	Mode        Mode        `json:"mode"`
	Provider    string      `json:"provider,omitempty"` // plugin name: "openai" | "anthropic"
	TTL         string      `json:"ttl,omitempty"`      // advanced: always set; standard: only when the file names it
	Breakpoints Breakpoints `json:"breakpoints"`        // advanced only; zero otherwise
}

// Builtin returns the built-in profile for name: "" and "disabled" are the disabled profile,
// "standard" the standard one.
func Builtin(name string) (Profile, bool) {
	switch name {
	case "", BuiltinDisabled:
		return Profile{Name: BuiltinDisabled, Mode: ModeDisabled}, true
	case BuiltinStandard:
		return Profile{Name: BuiltinStandard, Mode: ModeStandard}, true
	}
	return Profile{}, false
}

// ReservedName reports whether name is a built-in profile name, which no file may use.
func ReservedName(name string) bool {
	return name == BuiltinStandard || name == BuiltinDisabled
}
