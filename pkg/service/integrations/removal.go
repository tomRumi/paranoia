package integrations

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/environment"
	"agent_orchestrator/pkg/domain/integrations"
)

// Remove releases, then removes (design v3, "One lifecycle"). Every object's Remove reads who holds it once (planOf), refuses while a run that is going uses it or a holder cannot
// be released, writes a new version of each holder that can work without the object (or with the replacement the owner picked), and then takes the object away as a tombstone.
// Past runs and old versions are never rewritten.

// AgentMover writes new versions of agents (the agents service's SaveConfig). It is the one thing a Remove needs from outside the integrations' units: an agent's version is its own unit.
type AgentMover interface {
	// MoveModel writes the agent's next version with what held from (a whole provider, or one model of it) moved to the model to, in the field that holds it (the model, or the
	// subagent model); everything else as it is.
	MoveModel(ctx context.Context, by int64, agent string, from, to ModelRef) error
	// DropSkills writes the agent's next version without the skills of the source.
	DropSkills(ctx context.Context, by int64, agent, source string) error
}

// ModelRef names a provider's model; Model "" is the provider as a whole.
type ModelRef struct{ Provider, Model string }

// Plan is what the Remove dialog shows: who holds the object, and for each replacement a holder asks for, the names that may be picked.
type Plan struct {
	integrations.Removal
	Choices map[integrations.ObjectKind][]string
}

// target is the object a Remove acts on, as the holders name it.
type target struct {
	kind  integrations.ObjectKind
	name  string
	ids   []int64  // its row ids (a credential has one per field; a tool server's id is what environments list)
	names []string // the names of its rows (a credential's, as a tool server names them)
	skip  string   // what the replacement picker leaves out: a provider's name, a model's "<provider>/<model>"
	prov  string   // a model's provider
}

// planOf is the removal of the object: the one holders read of it, used by the dialog and by the release.
type planOf func(ctx context.Context, r integrations.Repos) (integrations.Removal, target, error)

// resolved are the replacements the owner picked, read and checked.
type resolved struct {
	server          integrations.ToolServer
	cred            integrations.Credential
	provider, model string
	host            string // the code host the projects move to
}

// outside writes the next version of a holder in a unit of its own (an agent's version, a project's pick of a code host: each is another service's unit, which cannot run inside
// ours). done says it wrote one (a holder it is not for is left alone). The unit then reads the holders again: what the moves released no longer holds the object, and anything
// that still does refuses it.
type outside func(ctx context.Context, by int64, tgt target, h integrations.Holder, res resolved) (done bool, err error)

// PartlyDone is a Remove that stopped after some holders were already written (an agent's version, a project's pick of another code host): those stay written, each is a recorded
// version, and pressing Remove again finishes the rest. It says which.
type PartlyDone struct {
	Err   error
	Moved []string
}

func (e *PartlyDone) Error() string {
	return fmt.Sprintf("%s Already written before it stopped, and kept: %s. Press Remove again to finish.", strings.TrimSpace(e.Err.Error()), strings.Join(e.Moved, ", "))
}

func (e *PartlyDone) Unwrap() error { return e.Err }

// Code is the status of the error it wraps.
func (e *PartlyDone) Code() int { return Code(e.Err) }

// remove is the one Remove: refuse (nothing is written), write what only another service writes (out), then in one unit read the holders again, release each, and take the object
// away with final. A holder that appeared meanwhile and cannot be released refuses the unit, and the unit changes nothing.
func remove(ctx context.Context, uow integrations.UnitOfWork, out outside, by int64, rep integrations.Replacements, plan planOf, final func(context.Context, integrations.Repos, integrations.Removal) error) error {
	if by <= 0 {
		return contract.Refuse(400, "a change needs the actor who made it")
	}
	rem, tgt, err := plan(ctx, uow.Read())
	if err != nil {
		return err
	}
	if err := rem.Refuse(rep); err != nil {
		return err
	}
	res, err := resolve(ctx, uow.Read(), tgt, rem, rep)
	if err != nil {
		return err
	}
	var moved []string
	partly := func(err error) error {
		if err == nil || len(moved) == 0 {
			return err
		}
		return &PartlyDone{Err: err, Moved: moved}
	}
	for _, h := range rem.Holders {
		if out == nil {
			break
		}
		done, err := out(ctx, by, tgt, h, res)
		if done {
			label := string(h.Kind)
			if tgt.kind == integrations.ObjCodeHost && h.Kind == integrations.UseCodeHost {
				label = "project (now on " + res.host + ")"
			}
			moved = append(moved, label+" "+h.Name)
		}
		if err != nil {
			return partly(err)
		}
	}
	return partly(uow.Do(ctx, func(ctx context.Context, r integrations.Repos) error {
		rem, tgt, err := plan(ctx, r)
		if err != nil {
			return err
		}
		if err := rem.Refuse(rep); err != nil { // whatever still holds it now, the moves included, refuses the unit: a holder that was moved is no longer read as one
			return err
		}
		for _, h := range rem.Holders {
			if err := release(ctx, r, by, tgt, h, res); err != nil {
				return err
			}
		}
		return final(ctx, r, rem)
	}))
}

// err0 is the outside's answer for one write: done when it went through.
func err0(err error) (bool, error) { return err == nil, err }

// agentsOutside is what a Remove asks of the agents service: each agent whose current version holds the object is written on the replacement model, or without the source's skills.
func agentsOutside(mv AgentMover) outside {
	return func(ctx context.Context, by int64, tgt target, h integrations.Holder, res resolved) (bool, error) {
		if h.Kind != integrations.UseAgent {
			return false, nil
		}
		if mv == nil {
			return false, contract.Refuse(503, "Agents cannot be changed on this instance, so %s %s is not released from agent %s. Nothing more was written.", tgt.kind, tgt.name, h.Name)
		}
		if tgt.kind == integrations.ObjSkillSource {
			return err0(mv.DropSkills(ctx, by, h.Name, tgt.name))
		}
		from := ModelRef{Provider: tgt.name}
		if tgt.kind == integrations.ObjModel {
			from = ModelRef{Provider: tgt.prov, Model: strings.TrimPrefix(tgt.name, tgt.prov+"/")}
		}
		return err0(mv.MoveModel(ctx, by, h.Name, from, ModelRef{Provider: res.provider, Model: res.model}))
	}
}

// resolve reads and checks the replacements the holders ask for, before anything is written.
func resolve(ctx context.Context, r integrations.Repos, tgt target, rem integrations.Removal, rep integrations.Replacements) (res resolved, err error) {
	for _, k := range rem.Kinds() {
		pick := rep[k]
		switch k {
		case integrations.ObjToolServer:
			if res.server, err = r.ToolServers().Get(ctx, pick); err != nil {
				return res, err
			}
			if res.server.ID == tgt.ids[0] {
				return res, contract.Refuse(422, "%s is the server being removed; pick another.", pick)
			}
		case integrations.ObjCredential:
			if res.cred, err = r.Credentials().Get(ctx, pick); err != nil {
				return res, err
			}
			if slices.Contains(tgt.ids, res.cred.ID) {
				return res, contract.Refuse(422, "%s is the credential being removed; pick another.", pick)
			}
			for _, h := range rem.Holders {
				if h.Needs != k {
					continue
				}
				if err := integrations.Offered(res.cred, integrations.For{Use: h.Kind, Project: holderProject(ctx, r, h)}); err != nil {
					return res, contract.Refuse(422, "%s", err.Error())
				}
			}
		case integrations.ObjModel:
			if res.provider, res.model, err = pickModel(ctx, r, tgt, pick); err != nil {
				return res, err
			}
		case integrations.ObjCodeHost:
			h, err := r.CodeHosts().Get(ctx, pick)
			if err != nil {
				return res, err
			}
			if h.ID == tgt.ids[0] {
				return res, contract.Refuse(422, "%s is the host being removed; pick another.", pick)
			}
			res.host = h.Name
		}
	}
	return res, nil
}

// holderProject is the project a holder is of, which the replacement credential must be allowed to: a tool server's scope, else the project the use names ("" = every project's).
func holderProject(ctx context.Context, r integrations.Repos, h integrations.Holder) string {
	if h.Kind == integrations.UseToolServer {
		if ts, err := r.ToolServers().Get(ctx, h.Name); err == nil {
			return ts.Scope.Project
		}
	}
	return h.Project
}

// pickModel is "<provider>/<model>": a model that is on, of a provider that is on, and not what is being removed.
func pickModel(ctx context.Context, r integrations.Repos, tgt target, pick string) (string, string, error) {
	prov, model, ok := strings.Cut(pick, "/")
	if !ok || model == "" {
		return "", "", contract.Refuse(422, "A model is picked as <provider>/<model>, for example openrouter/some-model.")
	}
	if pick == tgt.skip || (tgt.kind == integrations.ObjProvider && prov == tgt.name) {
		return "", "", contract.Refuse(422, "%s is what is being removed; pick another model.", pick)
	}
	p, err := r.Providers().Get(ctx, prov)
	if err != nil {
		return "", "", err
	}
	if !p.Enabled {
		return "", "", contract.Refuse(422, "Provider %s is switched off; pick a model of one that is on.", prov)
	}
	if !slices.ContainsFunc(p.Models, func(m integrations.Model) bool { return m.ID == model && m.Enabled }) {
		return "", "", contract.Refuse(422, "Provider %s has no model %s that is on.", prov, model)
	}
	return prov, model, nil
}

// release writes the next version of one holder, without the object or with the replacement, and records one history row for it. An agent is the caller's (releaseAgents).
func release(ctx context.Context, r integrations.Repos, by int64, tgt target, h integrations.Holder, res resolved) error {
	why := fmt.Sprintf("%s %s removed", strings.ReplaceAll(string(tgt.kind), "_", " "), tgt.name)
	switch {
	case tgt.kind == integrations.ObjToolServer && h.Kind == integrations.UseEnvironment:
		return editEnv(ctx, r, by, h.Name, why, func(ch *environment.Change) {
			ch.Extra = slices.DeleteFunc(ch.Extra, func(id int64) bool { return id == tgt.ids[0] })
		})
	case tgt.kind == integrations.ObjToolServer && h.Kind == integrations.UseTarget:
		t, err := r.Targets().Get(ctx, h.Project, h.Name)
		if err != nil {
			return err
		}
		if err := r.Targets().Drop(ctx, t.ID); err != nil {
			return err
		}
		return record(ctx, r, by, h, "target "+h.Name+" of "+h.Project+" removed with its tool server "+tgt.name+" ("+why+")")
	case tgt.kind == integrations.ObjToolServer && h.Kind == integrations.UseSlot:
		env, err := r.Environments().OfProject(ctx, h.Project)
		if err != nil {
			return err
		}
		if _, err := slotServer(ctx, r, h.Project, res.server.Name, 0); err != nil { // the rule of the Environment form: a slot takes no server given by a rule of its own, nor another project's
			return err
		}
		return editEnv(ctx, r, by, env, why+"; the slot "+h.Name+" now answers "+res.server.Name, func(ch *environment.Change) {
			ch.Slots[h.Name] = environment.SlotAnswer{Server: res.server.ID}
		})
	case tgt.kind == integrations.ObjCredential && h.Kind == integrations.UseEnvFile:
		return editEnv(ctx, r, by, h.Name, why, func(ch *environment.Change) {
			ch.Files = slices.DeleteFunc(ch.Files, func(f environment.FileUse) bool { return slices.Contains(tgt.ids, f.Secret) })
		})
	case tgt.kind == integrations.ObjSkillSource && h.Kind == integrations.UseProject:
		env, err := r.Environments().OfProject(ctx, h.Name)
		if err != nil {
			return err
		}
		return editEnv(ctx, r, by, env, why, func(ch *environment.Change) {
			ch.Skills = slices.DeleteFunc(ch.Skills, func(s string) bool { return skillSource(s) == tgt.name })
		})
	case tgt.kind == integrations.ObjCredential && h.Kind == integrations.UseProvider:
		p, err := r.Providers().Get(ctx, h.Name)
		if err != nil {
			return err
		}
		if err := r.Providers().SetKey(ctx, p.ID, res.cred.ID); err != nil {
			return err
		}
		return record(ctx, r, by, h, "provider "+h.Name+" key is now "+res.cred.Name+" ("+why+")")
	case tgt.kind == integrations.ObjCredential && h.Kind == integrations.UseCodeHost:
		ch, err := r.CodeHosts().Get(ctx, h.Name)
		if err != nil {
			return err
		}
		if err := r.CodeHosts().SetToken(ctx, ch.ID, res.cred.ID); err != nil {
			return err
		}
		return record(ctx, r, by, h, "code host "+h.Name+" token is now "+res.cred.Name+" ("+why+")")
	case tgt.kind == integrations.ObjCredential && h.Kind == integrations.UseSkillSource:
		src, err := r.SkillSources().Get(ctx, h.Name)
		if err != nil {
			return err
		}
		if err := r.SkillSources().SetCredential(ctx, src.ID, &res.cred.ID); err != nil {
			return err
		}
		return record(ctx, r, by, h, "skill source "+h.Name+" signs in with "+res.cred.Name+" ("+why+")")
	case tgt.kind == integrations.ObjCredential && h.Kind == integrations.UseToolServer:
		return replaceSignIn(ctx, r, by, tgt, h, res, why)
	}
	return contract.Refuse(409, "%s %s holds %s %s and nothing here releases it.", h.Kind, h.Name, tgt.kind, tgt.name)
}

// replaceSignIn gives a tool server another credential where it named a removed one (its token, or its basic-auth user). A server that names it in no field the page edits
// (a read-only secret) is refused in words.
func replaceSignIn(ctx context.Context, r integrations.Repos, by int64, tgt target, h integrations.Holder, res resolved, why string) error {
	ts, err := r.ToolServers().Get(ctx, h.Name)
	if err != nil {
		return err
	}
	switch {
	case slices.Contains(tgt.names, ts.Auth.Cred):
		ts.Auth.Cred = res.cred.Name
	case ts.Auth.Kind == integrations.SignInBasic && slices.Contains(tgt.names, ts.Auth.User):
		ts.Auth.User = res.cred.Name
	default:
		return contract.Refuse(409, "Tool server %s names %s as its read-only secret, which this page does not change: take it out on the server's own page first.", ts.Name, tgt.name)
	}
	if _, _, err := r.ToolServers().Save(ctx, integrations.ToolServerSave{Server: ts, By: by, Person: true, KeepScope: true}); err != nil {
		return err
	}
	return record(ctx, r, by, h, "tool server "+ts.Name+" signs in with "+res.cred.Name+" ("+why+")")
}

// editEnv is the next version of an environment with edit applied to what the form carries; one history row says what.
func editEnv(ctx context.Context, r integrations.Repos, by int64, env, why string, edit func(*environment.Change)) error {
	c, err := r.Environments().Get(ctx, env)
	if err != nil {
		return err
	}
	ch := environment.Change{Limits: c.Limits, Browser: c.Browser, Dangerous: c.Dangerous, Note: why, Egress: slices.Clone(c.Egress), Files: slices.Clone(c.Files), Extra: slices.Clone(c.Extra),
		Slots: map[string]environment.SlotAnswer{}, Skills: slices.Clone(c.Skills), CacheFolders: slices.Clone(c.CacheFolders), CacheCommand: c.CacheCommand}
	for k, v := range c.Slots {
		ch.Slots[k] = v
	}
	edit(&ch)
	v, err := r.Environments().Save(ctx, by, c.Name, c.Version, ch)
	if err != nil {
		return err
	}
	e := integrations.HistoryEntry{Actor: by, Kind: "config", Action: "env.saved", Link: "/integrations/defaults/" + c.Name, Summary: fmt.Sprintf("%s environment v%d: %s", c.Name, v, why)}
	if c.Project != "" {
		sc, err := r.Projects().Scope(ctx, c.Project)
		if err != nil {
			return err
		}
		e.ProjectID, e.Link = projectID(sc), "/projects/"+c.Project+"/container"
	}
	return r.History().Record(ctx, e)
}

// record is the history row of a holder released by a change that is not an environment version.
func record(ctx context.Context, r integrations.Repos, by int64, h integrations.Holder, summary string) error {
	return r.History().Record(ctx, integrations.HistoryEntry{Actor: by, Kind: "config", Action: "released", Link: h.Href, Summary: summary})
}

// skillSource is the source of a qualified skill name: a bare name is local's.
func skillSource(skill string) string {
	if src, _, ok := strings.Cut(skill, "/"); ok {
		return src
	}
	return "local"
}

// releasedWords says in a history summary what a Remove released: "released 2 holders (environment a, agent b)".
func releasedWords(rem integrations.Removal) string {
	if len(rem.Holders) == 0 {
		return "nothing held it"
	}
	var who []string
	for _, h := range rem.Holders {
		who = append(who, string(h.Kind)+" "+h.Name)
	}
	return fmt.Sprintf("released %d holder(s): %s", len(who), strings.Join(who, ", "))
}

// choices are the replacements the holders of rem ask for, by kind, as names that may be picked.
func choices(ctx context.Context, r integrations.Repos, tgt target, rem integrations.Removal) (map[integrations.ObjectKind][]string, error) {
	out := map[integrations.ObjectKind][]string{}
	for _, k := range rem.Kinds() {
		switch k {
		case integrations.ObjToolServer:
			all, err := r.ToolServers().List(ctx)
			if err != nil {
				return nil, err
			}
			for _, s := range all {
				ok := s.ID != tgt.ids[0]
				for _, h := range rem.Holders { // the rule of the slots it would answer, each of its own project
					if ok && h.Needs == k && h.Kind == integrations.UseSlot {
						_, err := slotServer(ctx, r, h.Project, s.Name, 0)
						ok = err == nil
					}
				}
				if ok {
					out[k] = append(out[k], s.Name)
				}
			}
		case integrations.ObjCredential:
			all, err := r.Credentials().List(ctx, integrations.CredentialFilter{})
			if err != nil {
				return nil, err
			}
			for _, c := range all {
				if slices.Contains(tgt.ids, c.ID) {
					continue
				}
				ok := true
				for _, h := range rem.Holders {
					if h.Needs == k && integrations.Offered(c, integrations.For{Use: h.Kind, Project: holderProject(ctx, r, h)}) != nil {
						ok = false
					}
				}
				if ok {
					out[k] = append(out[k], c.Name)
				}
			}
		case integrations.ObjCodeHost:
			all, err := r.CodeHosts().List(ctx)
			if err != nil {
				return nil, err
			}
			for _, h := range all {
				if h.ID != tgt.ids[0] && h.Token != nil {
					out[k] = append(out[k], h.Name)
				}
			}
		case integrations.ObjModel:
			all, err := r.Providers().List(ctx)
			if err != nil {
				return nil, err
			}
			for _, p := range all {
				for _, m := range p.Models {
					if p.Enabled && m.Enabled && p.Name+"/"+m.ID != tgt.skip && !(tgt.kind == integrations.ObjProvider && p.Name == tgt.name) {
						out[k] = append(out[k], p.Name+"/"+m.ID)
					}
				}
			}
		}
	}
	return out, nil
}

// plan is the dialog's read: the holders and the pickable replacements.
func plan(ctx context.Context, uow integrations.UnitOfWork, p planOf) (Plan, error) {
	r := uow.Read()
	rem, tgt, err := p(ctx, r)
	if err != nil {
		return Plan{}, err
	}
	ch, err := choices(ctx, r, tgt, rem)
	return Plan{Removal: rem, Choices: ch}, err
}
