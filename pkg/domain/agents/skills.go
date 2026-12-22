package agents

import (
	"slices"
	"strings"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/integrations"
)

// ParseSkills is the Skills field of the Config form: names separated by commas, spaces or lines, each a skill of the local source or <source>/<skill>, each once. A name no source holds is
// kept (the plan page and the run say so, with a link back to this field); only a name that is no name is refused.
func ParseSkills(text string) ([]string, error) {
	out := []string{}
	for _, n := range strings.FieldsFunc(text, func(r rune) bool { return r == ',' || r == ' ' || r == '\n' || r == '\r' || r == '\t' }) {
		if _, _, err := integrations.ParseSkillName(n); err != nil {
			return nil, contract.Refuse(422, "The skills field: %s.", err.Error())
		}
		if !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out, nil
}
