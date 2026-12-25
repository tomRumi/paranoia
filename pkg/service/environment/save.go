package environment

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/environment"
	"agent_orchestrator/pkg/domain/integrations"
	svc "agent_orchestrator/pkg/service/integrations"
)

// Input is the form as it was posted.
type Input struct {
	Base               int // the version the form was opened on: a save over a newer one is refused
	Limits             environment.Limits
	Browser, Dangerous bool
	Note               string
	Egress             string // one "host mode" per line
	Files              []environment.FileUse
	Extra              []int64
	Slots              map[string]string // slot -> a server's name, NoneChoice, or "" (no answer)
	Skills             []string
	CacheFolders       string // one folder per line (PAR-180)
	CacheCommand       string
	Image              string // the template's and the system project's: an image to pin ("" or the current one: unchanged)
}

// Part is the part of an environment a form saves. A project's Container, Websites and Secrets tabs each save their own part as one new version and keep every other part as it is; the
// defaults page of the template and the system project's environment save all of them (PartAll).
type Part int

const (
	PartContainer Part = 1 << iota // limits, browser, dangerous tools, the tool servers every run gets, the slots, the skills, the image pin
	PartWebsites                   // the websites runs may open
	PartSecrets                    // the secret files
	PartAll       = PartContainer | PartWebsites | PartSecrets
)

// NoTarget says whether the environment holds the answer "this project works on no target".
func (s *Service) NoTarget(ctx context.Context, ref Ref) (bool, error) {
	c, err := s.Find(ctx, ref)
	return c.Slots[environment.TargetSlot].None, err
}

// SetNoTarget sets or clears the one answer of the slot target the environment keeps: None, "this project works on no target" (the Targets tab offers it while the project has none). As a
// new version with a history row; setting what is already set writes nothing. The project's targets, when it has any, answer the slot whatever this says.
func (s *Service) SetNoTarget(ctx context.Context, by int64, ref Ref, none bool) (int, error) {
	c, err := s.Find(ctx, ref)
	if err != nil {
		return 0, err
	}
	if c.Slots[environment.TargetSlot].None == none {
		return c.Version, nil
	}
	slots := maps.Clone(c.Slots)
	if slots == nil {
		slots = map[string]environment.SlotAnswer{}
	}
	if none {
		slots[environment.TargetSlot] = environment.SlotAnswer{None: true}
	} else {
		delete(slots, environment.TargetSlot)
	}
	ch, err := s.change(ctx, c, 0, Input{})
	if err != nil {
		return 0, err
	}
	ch.Slots, ch.Note = slots, "the project works on no target"
	if !none {
		ch.Note = "the project works on a target again"
	}
	return s.write(ctx, by, c, ch)
}

// Save holds the form to every rule the page offers by (a crafted form gets no more than the page shows), then writes it as one new version with one history row per
// section it changes, in one unit of work. A form opened on an older version is refused (409); a form that changes nothing writes nothing and returns the current version.
func (s *Service) Save(ctx context.Context, by int64, ref Ref, in Input) (int, error) {
	return s.SavePart(ctx, by, ref, PartAll, in)
}

// SavePart is Save for the fields of one part: the others are kept as they are, whatever the form holds of them (a tab posts only its own).
func (s *Service) SavePart(ctx context.Context, by int64, ref Ref, part Part, in Input) (int, error) {
	c, err := s.Find(ctx, ref)
	if err != nil {
		return 0, err
	}
	if in.Base != c.Version {
		return 0, contract.Refuse(409, "Not saved: version %d was saved meanwhile. Reload to see it, then make your change again.", c.Version)
	}
	ch, err := s.change(ctx, c, part, in)
	if err != nil {
		return 0, err
	}
	return s.write(ctx, by, c, ch)
}

// change is the form held to its rules, as the next version's fields: the part's from the form, every other part as c has it.
func (s *Service) change(ctx context.Context, c environment.Current, part Part, in Input) (environment.Change, error) {
	ch := environment.Change{Limits: c.Limits, Browser: c.Browser, Dangerous: c.Dangerous, Note: strings.TrimSpace(in.Note), Egress: c.Egress, Files: c.Files, Extra: c.Extra, Slots: c.Slots, Skills: c.Skills,
		CacheFolders: c.CacheFolders, CacheCommand: c.CacheCommand}
	var err error
	if part&PartContainer != 0 {
		if err := in.Limits.Check(); err != nil {
			return ch, contract.Refuse(422, "%s", err.Error())
		}
		ch.Limits, ch.Browser, ch.Dangerous, ch.Extra, ch.Skills = in.Limits, in.Browser, in.Dangerous, in.Extra, in.Skills
		if err := s.ToolServers.Pickable(ctx, c.Project, in.Extra, c.Extra); err != nil {
			return ch, err
		}
		if ch.Slots, err = s.slots(ctx, c, in.Slots); err != nil {
			return ch, err
		}
		if err := s.skills(ctx, c.Skills, in.Skills); err != nil {
			return ch, err
		}
		if ch.Pin, err = s.pinFor(ctx, c, in.Image); err != nil {
			return ch, err
		}
		folders, problem := environment.CacheFolders(in.CacheFolders)
		ch.CacheFolders, ch.CacheCommand = folders, strings.TrimSpace(strings.ReplaceAll(in.CacheCommand, "\r\n", "\n"))
		if problem == "" {
			problem = environment.CacheSetting(ch.CacheFolders, ch.CacheCommand)
		}
		if problem != "" {
			return ch, contract.Refuse(422, "%s Nothing was saved.", problem)
		}
	}
	if part&PartWebsites != 0 {
		never, err := s.never(ctx)
		if err != nil {
			return ch, err
		}
		if ch.Egress, err = environment.ParseEgress(in.Egress, never); err != nil {
			return ch, contract.Refuse(422, "%s", err.Error())
		}
	}
	if part&PartSecrets != 0 {
		if ch.Files, err = s.files(ctx, c.Project, in.Files); err != nil {
			return ch, err
		}
	}
	return ch, nil
}

// files holds each secret file to the picker's rule (Credentials.Allowed: a secret-file credential of the project or a shared one) and to one file name each.
func (s *Service) files(ctx context.Context, project string, in []environment.FileUse) ([]environment.FileUse, error) {
	out, names := []environment.FileUse{}, map[string]bool{}
	for _, u := range in {
		c, err := s.Credentials.Allowed(ctx, u.Secret, integrations.For{Use: integrations.UseEnvFile, Project: project})
		if err != nil {
			if svc.Code(err) == 404 {
				return nil, contract.Refuse(422, "There is no secret with id %d. Pick from the list.", u.Secret)
			}
			return nil, err
		}
		if !environment.SecretFileName(u.File) {
			return nil, contract.Refuse(422, "Secret %s: give the file name it is mounted as (letters, digits, dot, dash, underscore; up to 64, starting with a letter or digit).", c.DisplayName())
		}
		if names[u.File] {
			return nil, contract.Refuse(422, "Two secrets would be mounted as %s. Give each its own file name.", u.File)
		}
		names[u.File] = true
		out = append(out, u)
	}
	return out, nil
}

// slots holds each answer: a slot the workflow asks for (or one answered already, kept or removed), answered with None or with a server the project may use (the picker),
// each of whose credentials a run of this project may be given; a held answer stays as it is.
func (s *Service) slots(ctx context.Context, c environment.Current, in map[string]string) (map[string]environment.SlotAnswer, error) {
	out, err := s.slotAnswers(ctx, c, in)
	if held, ok := c.Slots[environment.TargetSlot]; ok && err == nil { // the project's targets answer this slot (migration 0740); the form neither takes nor drops the answer it holds
		out[environment.TargetSlot] = held
	}
	return out, err
}

func (s *Service) slotAnswers(ctx context.Context, c environment.Current, in map[string]string) (map[string]environment.SlotAnswer, error) {
	out := map[string]environment.SlotAnswer{}
	if len(in) == 0 {
		return out, nil
	}
	if !OwnsWorkflow(c) {
		return nil, contract.Refuse(422, "Only a project's environment answers the slots its workflow asks for.")
	}
	nodes, _, err := s.UoW.Read().Environments().Workflow(ctx, c.Project)
	if err != nil {
		return nil, err
	}
	asked := environment.AskedSlots(nodes)
	for slot, choice := range in {
		held, isHeld := c.Slots[slot]
		switch {
		case slot == environment.TargetSlot: // set on the project's Targets tab
			continue
		case strings.TrimSpace(choice) == "":
			continue
		case !environment.SlotName(slot):
			return nil, contract.Refuse(422, "The slot %q must be lower case letters, digits, hyphens and underscores, starting with a letter.", slot)
		case asked[slot] == nil && !isHeld:
			return nil, contract.Refuse(422, "No node of the workflow asks for the slot %s, so it has nothing to answer.", slot)
		case choice == NoneChoice:
			out[slot] = environment.SlotAnswer{None: true}
			continue
		}
		a, err := s.slotServer(ctx, c.Project, strings.TrimSpace(choice), held)
		if err != nil {
			return nil, err
		}
		out[slot] = a
	}
	return out, nil
}

// slotServer is the answer of the server named: one a slot of the project may have (integrations.ToolServers.SlotServer: the one rule), or the server the slot holds already.
func (s *Service) slotServer(ctx context.Context, project string, name string, held environment.SlotAnswer) (environment.SlotAnswer, error) {
	x, err := s.ToolServers.SlotServer(ctx, project, name, held.Server)
	if err != nil {
		return held, err
	}
	if x.ID == held.Server {
		return held, nil
	}
	return environment.SlotAnswer{Server: x.ID}, nil
}

// skills holds the picked skills: each a skill of a registered source that a run can be given now (SkillSources.Resolve), unless the environment holds it already, and no
// two with one name (a run gets one directory per name under /skills).
func (s *Service) skills(ctx context.Context, held, in []string) error {
	byName := map[string]string{}
	var added []string
	for _, n := range in {
		_, skill, err := integrations.ParseSkillName(n)
		if err != nil {
			return contract.Refuse(422, "%s", err.Error())
		}
		if other, ok := byName[skill]; ok && other != n {
			return contract.Refuse(422, "The skills %s and %s have one name, %s: a run gets one folder per name under /skills, so pick one of them.", other, n, skill)
		}
		byName[skill] = n
		if !slices.Contains(held, n) {
			added = append(added, n)
		}
	}
	if len(added) == 0 {
		return nil
	}
	if s.SkillSources == nil {
		return contract.Refuse(503, "%s", svc.NoSkillStore)
	}
	_, err := s.SkillSources.Resolve(ctx, added)
	return err
}

// pinFor is the pin of a different image: only for the template and the system project's (a project's image is changed on its Image page), and only when this box has it.
func (s *Service) pinFor(ctx context.Context, c environment.Current, ref string) (*environment.Pin, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" || ref == c.Image.Ref {
		return nil, nil
	}
	if OwnsWorkflow(c) {
		return nil, contract.Refuse(422, "A project's image is changed on its Container tab, Image page. Nothing was saved.")
	}
	return s.pin(ctx, ref)
}

func (s *Service) pin(ctx context.Context, ref string) (*environment.Pin, error) {
	if strings.ContainsAny(ref, " \t\r\n") {
		return nil, contract.Refuse(422, "The image reference has no spaces (for example registry.example/env/name:1).")
	}
	if s.Pin == nil {
		return nil, contract.Refuse(503, "This instance cannot look at images. Run ao env-image on the box instead.")
	}
	p, err := s.Pin(ctx, ref)
	if err != nil {
		return nil, contract.Refuse(422, "Not pinned: %v. Nothing was saved; the current version keeps serving runs.", err)
	}
	if _, err := contract.PinnedImage(p.Ref, p.Digest); err != nil {
		return nil, contract.Refuse(422, "Not pinned: %v. Nothing was saved; the current version keeps serving runs.", err)
	}
	return &p, nil
}

// PinImage makes an image on this box the project's: the next version of its environment holds the image's digest and labels, everything else as it is.
func (s *Service) PinImage(ctx context.Context, by int64, project, ref string) (int, error) {
	c, err := s.Find(ctx, Ref{Project: project})
	if err != nil {
		return 0, err
	}
	p, err := s.pin(ctx, ref)
	if err != nil {
		return 0, err
	}
	ch := environment.Change{Limits: c.Limits, Browser: c.Browser, Dangerous: c.Dangerous, Note: "image " + p.Ref + " pinned", Egress: c.Egress, Files: c.Files, Extra: c.Extra,
		Slots: c.Slots, Skills: c.Skills, Pin: p, CacheFolders: c.CacheFolders, CacheCommand: c.CacheCommand}
	return s.write(ctx, by, c, ch)
}

// write saves ch as the next version of c and records one history row per section it changes; a change of nothing writes nothing.
func (s *Service) write(ctx context.Context, by int64, c environment.Current, ch environment.Change) (int, error) {
	rows := changes(c, ch)
	if len(rows) == 0 && ch.Note == c.Note {
		return c.Version, nil
	}
	var pid *int64
	if c.Project != "" {
		if sc, err := s.UoW.Read().Projects().Scope(ctx, c.Project); err == nil {
			pid = &sc.ProjectID
		}
	}
	var v int
	err := s.UoW.Do(ctx, func(ctx context.Context, r integrations.Repos) error {
		var err error
		if v, err = r.Environments().Save(ctx, by, c.Name, c.Version, ch); err != nil {
			return err
		}
		if len(rows) == 0 {
			rows = []string{"note: " + ch.Note}
		}
		for _, row := range rows {
			if err := r.History().Record(ctx, integrations.HistoryEntry{Actor: by, Kind: "config", Action: "env.saved", ProjectID: pid, Link: Home(c),
				Summary: fmt.Sprintf("%s environment v%d: %s", c.Name, v, row)}); err != nil {
				return err
			}
		}
		return nil
	})
	return v, err
}

// changes is one line per section of the form that ch changes, in words, names only.
func changes(c environment.Current, ch environment.Change) []string {
	var out []string
	if ch.Pin != nil {
		img, err := contract.PinnedImage(ch.Pin.Ref, ch.Pin.Digest)
		if err != nil { // pin() refused such a pin already; the line names the reference as it is
			img = ch.Pin.Ref
		}
		out = append(out, "image "+img)
	}
	if !slices.Equal(c.Egress, ch.Egress) {
		out = append(out, fmt.Sprintf("network: %d egress hosts", len(ch.Egress)))
	}
	if !maps.Equal(c.Slots, ch.Slots) || !slices.Equal(c.Extra, ch.Extra) {
		out = append(out, fmt.Sprintf("tool servers: slots %s answered; every run also gets %d", strings.Join(environment.SlotNames(ch.Slots), ", "), len(ch.Extra)))
	}
	if !slices.Equal(c.Skills, ch.Skills) {
		out = append(out, "skills: "+strings.Join(ch.Skills, ", "))
	}
	if !slices.Equal(c.Files, ch.Files) {
		var names []string
		for _, f := range ch.Files {
			names = append(names, f.File)
		}
		out = append(out, "secret files: "+strings.Join(names, ", "))
	}
	if c.Limits != ch.Limits || c.Browser != ch.Browser || c.Dangerous != ch.Dangerous {
		out = append(out, fmt.Sprintf("limits: memory %s, %g CPUs, %d processes, %d MB state, browser %s, dangerous tools %s", ch.Limits.Memory, ch.Limits.CPUs, ch.Limits.Pids, ch.Limits.StateMB,
			words(ch.Browser, "on", "off"), words(ch.Dangerous, "allowed", "not allowed")))
	}
	if !slices.Equal(c.CacheFolders, ch.CacheFolders) || c.CacheCommand != ch.CacheCommand {
		if len(ch.CacheFolders) == 0 {
			out = append(out, "build caches: off")
		} else {
			out = append(out, "build caches: "+strings.Join(ch.CacheFolders, ", ")+", filled by the command of this version")
		}
	}
	return out
}

func words(b bool, yes, no string) string {
	if b {
		return yes
	}
	return no
}
