package launcher

import (
	"context"
	"fmt"

	"agent_orchestrator/pkg/contract"
)

// SkillMounts are what a run gets for skills: one mount per skill; Write is empty unless the agent has skill_write. Hidden names the mounted skills whose SKILL.md says
// `user-invocable: false`, read host-side from the export (a harness may leave them out of what it lists).
type SkillMounts struct {
	Skills []SkillMount
	Write  string
	Hidden []string
}

// Given is what the launcher itself gave a run, recorded beside what its harness reports (design v3 M4 §6.3): the pinned image, the skills it mounted, the egress list it wrote.
type Given struct {
	Image  string   `json:"image"`
	Skills []string `json:"skills"`
	Hidden []string `json:"hidden,omitempty"` // the mounted skills whose SKILL.md says user-invocable: false (SkillMounts.Hidden)
	Egress []string `json:"egress"`
	Base   int64    `json:"base,omitempty"` // the shared build cache the run starts on (ao.build_bases)
}

// placeSkills is Prepare's skills step (design v3 M4 §6.1, §6.3): the Skills hook places the run's skills (it records their commits on the run), and Gave records what the
// launcher gives the run: the pinned image, the skills it mounts, the egress list it wrote. Both are asked again on every launch tick and change nothing the second time.
func (w *Walls) placeSkills(ctx context.Context, sp contract.WakeSpec, hosts []string, base int64) error {
	g := Given{Image: sp.Image, Egress: hosts, Base: base}
	if w.Skills != nil {
		m, err := w.Skills(ctx, sp)
		if pe := missingImage(err); pe != nil { // a skill_write run is not given a clone its take-back's image could not hand back
			return pe
		}
		if err != nil {
			return fmt.Errorf("skills: %w", err)
		}
		for _, k := range m.Skills {
			g.Skills = append(g.Skills, k.Name)
		}
		g.Hidden = m.Hidden
	}
	if w.Gave != nil {
		if err := w.Gave(ctx, sp, g); err != nil {
			return fmt.Errorf("record what the run is given: %w", err)
		}
	}
	return nil
}
