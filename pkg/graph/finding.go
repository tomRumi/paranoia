package graph

// Finding is one rule a graph breaks, with where it is: the node it is about (empty for a rule of the whole graph) and, for a rule of the moves table, the role and the move.
// Validate and Bind return the texts only; Check and BindCheck return the findings, for the designer to draw on the node or the grid cell.
type Finding struct {
	Node string `json:"node,omitempty"`
	Role string `json:"role,omitempty"`
	From string `json:"from,omitempty"`
	To   string `json:"to,omitempty"`
	Text string `json:"text"`
	// Code names a finding the owner fixes on one page of its own (a typed reason, so no one reads the text to find where): CodeEvidenceKind
	Code string `json:"code,omitempty"`
	// Retired: the rule is one a version saved before may still break (an evidence kind retired since); SplitRetired leaves it out
	Retired bool `json:"retired,omitempty"`
}

// CodeEvidenceKind: the project declares no evidence kind a tester's pass can be judged by (pkg/proof Unjudgeable); fixed in the project's settings, field evidence_kind.
const CodeEvidenceKind = "evidence_kind"

// CodeGoals: the project has no goals written; a run needs them (pkg/ready project_goals_empty), a settings save does not. Fixed in the project's settings, field goals.
const CodeGoals = "goals"

// GoalsGapText is the one sentence of a project having no goals written: the turn-on, the project and plan pages (pkg/wfbind GoalsGap) and the readiness of a project's run (pkg/ready) all say it; a run with no project names the system project's page instead.
const GoalsGapText = "The project has no goals written, so no run starts. Agents work for the goals: write them under Goals in the project's settings."

// SplitRetired splits findings into those a version that is already stored must not have (every one but Retired) and the retired ones. A restore (pkg/seed Import of an export) writes the owner's versions as they
// are, so an export of a live box is never refused for a rule that came after its versions were saved; a save in the designer still checks them all.
func SplitRetired(f []Finding) (must, retired []Finding) {
	for _, x := range f {
		if x.Retired {
			retired = append(retired, x)
		} else {
			must = append(must, x)
		}
	}
	return must, retired
}

func texts(f []Finding) []string {
	var out []string
	for _, x := range f {
		out = append(out, x.Text)
	}
	return out
}

// EvidenceKinds lists the kinds a gate may ask for, sorted (the designer's choices).
func EvidenceKinds() []string { return sortedKeys(evidenceKinds) }
