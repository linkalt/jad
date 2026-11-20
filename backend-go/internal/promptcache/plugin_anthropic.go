package promptcache

// anthropicTTLs are the Anthropic cache_control TTLs, shortest first.
var anthropicTTLs = ttlSet{"5m", "1h"}

// anthropicPlugin validates Anthropic profiles. Its wire stamping runs inside
// anthropicadapter from the Plan carried on the request context.
type anthropicPlugin struct{}

func (anthropicPlugin) Name() string                { return "anthropic" }
func (anthropicPlugin) MaxBreakpoints() int         { return 4 }
func (anthropicPlugin) SupportsAPI(api string) bool { return api == APIAnthropicMessages }
func (anthropicPlugin) DefaultTTL() string          { return "5m" }
func (p anthropicPlugin) ValidateTTL(ttl string) error {
	return anthropicTTLs.validate(p.Name(), ttl)
}
func (anthropicPlugin) TTLOrder(ttl string) int { return anthropicTTLs.order(ttl) }
func (anthropicPlugin) ttls() ttlSet            { return anthropicTTLs }
