package execenv

// runProvider exports the facts of the run that have no file (design §5.9). Both come from
// the call, so they are reported even when the run has no RunInfo.
type runProvider struct{}

func (runProvider) Spec() ProviderSpec {
	return ProviderSpec{
		Section: "run",
		Variables: []VarSpec{
			{Name: "JAD_AGENT_KIND", Kind: VarValue, Description: "profile, or subagent when the call runs inside a sub-agent. A delegated profile run is a profile."},
			{Name: "JAD_PLAN_MODE", Kind: VarValue, Description: "1 when the owning run is in plan mode, otherwise 0; captured before exec's read_only normalization."},
		},
	}
}

func (runProvider) Build(src Source, out *Builder) error {
	kind := "profile"
	if src.AgentDepth > 0 {
		kind = "subagent"
	}
	out.Value("JAD_AGENT_KIND", kind)
	out.Manifest("kind", kind)

	plan := "0"
	if src.OwnerPlanMode {
		plan = "1"
	}
	out.Value("JAD_PLAN_MODE", plan)
	out.Manifest("plan_mode", src.OwnerPlanMode)
	return nil
}
