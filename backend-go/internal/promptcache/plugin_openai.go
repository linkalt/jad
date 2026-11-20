package promptcache

import "encoding/json"

// openaiTTLs are the Responses prompt-cache TTLs, shortest first.
var openaiTTLs = ttlSet{"30m", "12h"}

// openaiPlugin writes prompt_cache_options and prompt_cache_breakpoint into Responses bodies.
type openaiPlugin struct{}

func (openaiPlugin) Name() string                { return "openai" }
func (openaiPlugin) MaxBreakpoints() int         { return 4 }
func (openaiPlugin) SupportsAPI(api string) bool { return api == APIResponses }
func (openaiPlugin) DefaultTTL() string          { return "30m" }
func (p openaiPlugin) ValidateTTL(ttl string) error {
	return openaiTTLs.validate(p.Name(), ttl)
}
func (openaiPlugin) TTLOrder(ttl string) int { return openaiTTLs.order(ttl) }
func (openaiPlugin) ttls() ttlSet            { return openaiTTLs }

// Rebuild stamps plan onto a Responses body (see rebuildResponses).
func (p openaiPlugin) Rebuild(body json.RawMessage, plan Plan) (json.RawMessage, error) {
	return rebuildResponses(body, plan, p.TTLOrder)
}
