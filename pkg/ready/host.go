package ready

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/cut"
	"agent_orchestrator/pkg/domain/environment"
	"agent_orchestrator/pkg/graph"
	"agent_orchestrator/pkg/store"
)

// Rows is design 10.1's "Host side" table, once. Every row is either Checked here (a function and a failing test, host_test.go), done by the Engine (named, so the rule stays in
// ONE place), or Pending for the increment that brings what it checks. A row cannot be in two of these.
var Rows = []Row{
	{"factory_paused", Environment, Engine, "pkg/engine/run.go: the start waits (waiting_infra) while the factory is paused or the project inactive"},
	{"project_inactive", Environment, Engine, "same place"},
	{"project_env_missing", Configuration, Checked, ""},
	{"connector_check", Environment, Engine, "pkg/engine/connector.go ensureRestorePoint: the connector's check runs before every restore point (so before Implement, the publish gate and the publish); not ok = Blocked INFRA with its problems"},
	{"disk_full", Environment, Checked, ""},
	{"postgres_down", Environment, Engine, "the run was written by the engine in a transaction: the database answers or there is no run"},
	{"vault_sealed", Environment, Checked, ""},
	{"squid_down", Environment, Checked, ""},
	{"memory_down", Environment, Checked, ""},
	{"broker_down", Environment, Checked, ""},
	{"project_goals_empty", Configuration, Checked, ""},
	{"instructions_missing", Configuration, Checked, ""},
	{"common_rules_missing", Configuration, Checked, ""},
	{"settings_missing", Configuration, Checked, ""},
	{"secret_missing", Configuration, Checked, ""},
	{"image_absent", Environment, Checked, ""},
	{"harness_tree_changed", Configuration, Checked, ""},
	{"harness_not_proven", Configuration, Checked, ""},
	{"provider_harness_pair", Configuration, Checked, ""},
	{"provider_host_refused", Configuration, Checked, ""},
	{"skills_missing", Configuration, Checked, ""},
	{"memory_binding_missing", Configuration, Checked, ""},
	{"project_incomplete", Configuration, Checked, ""},
	{"browser_profile_stale", Configuration, Checked, ""},
	{"stdio_server_not_in_image", Configuration, Checked, ""},
	{"image_lacks_harness_needs", Configuration, Checked, ""},
}

// Row describes one finding of the table.
type Row struct {
	Code  string
	Class Class
	Where Where
	Note  string
}

// Where says who owns the check.
type Where int

const (
	Checked Where = iota // by this package
	Engine               // by the engine, at the start
	Pending              // by a later increment
)

// Probes are the things this package asks the outside world, as functions, so a test can make each of them fail and the product wires the real ones.
type Probes struct {
	DiskUsedPercent func(path string) (int, error)
	VaultUnsealed   func(ctx context.Context) error
	SquidUp         func(ctx context.Context) error
	MemoryUp        func(ctx context.Context) error
	BrokerUp        func(ctx context.Context) error
	ImagePresent    func(ctx context.Context, ref string) (bool, error)
	SecretExists    func(ctx context.Context, bao string) (bool, error) // "mount/path"
	TreeHash        func(dir string) (string, error)
	// BrowserProfile is nil when the browser's seccomp profile is the one podman's default generates now; asked only for a run in a browser environment.
	BrowserProfile func(ctx context.Context) error
	// SkillsMissing is, of the skills asked for, the words of each one the run cannot be given (asked of the resolver the launcher places skills with: cmd/ao skillsMissing,
	// SkillSources.Missing), each naming its source. nil: this instance has no skills store, and no run is told about skills.
	SkillsMissing func(ctx context.Context, names, sources []string) ([]string, error)
}

// Querier is the part of a pgx pool the host check reads with.
type Querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// CredentialFor is the ONE rule for which credential of an MCP server a run is given (design 6.4). A run that is not rw uses the server's read-only credential only when the
// server's ro_strategy is source_credential (the credential itself is the wall) and one is set; every other run, and every other strategy, uses the rw credential, which the
// gateway keeps outside the container. The broker's grant and this package's secret check both call it. nil: the server has no credential for the run.
func CredentialFor(mode, strategy string, rw, ro *int64) *int64 {
	if mode != "rw" && strategy == "source_credential" && ro != nil {
		return ro
	}
	return rw
}

// Host checks the host side of a run's readiness.
type Host struct {
	DB     Querier
	P      Probes
	RunDir string // where disk usage is measured
}

// RequiredSettings are the settings the engine and launcher read; a missing one is a configuration problem, never a silent code default (audit #31).
var RequiredSettings = []string{"max_agents_global", "backoff_minutes", "no_progress_minutes", "run_horizon_hours", "paused", "egress_never_hosts"}

// facts is what one run's readiness needs from the database, read once.
type facts struct {
	Goals                                 string
	SystemSlug                            string // the system project's: a run with no project of its own works for its goals
	ProjectEnv                            bool   // the run has no project, or its project owns an env (design fn-projenv 4)
	HasCommon, HasInstr                   bool
	ImageRef, Digest                      string
	HarnessName, HarnessPath, HarnessTree string
	ContractOK                            bool
	Manifest                              []byte
	ProviderName, ProviderAuth            string
	ProviderURL                           string   // the provider's base_url: an https one is reached through the proxy, so its host is on the run's egress list (ProviderHosts)
	ProviderModule                        string   // the provider's module ("" = added by hand): the readiness words name it
	ProviderEgress                        []string // providers.egress_hosts (nil = from before 0728); ProviderHosts reads it with the base URL
	Never                                 []string // the never list (NeverHosts); NeverErr when it cannot be read
	NeverErr                              error
	EnvName                               string
	EnvVersion                            int
	Egress                                []byte // the env version's egress JSON (EgressHosts reads it)
	HarnessWanted                         string
	SecretPaths                           []string
	SettingsHave                          map[string]bool
	DiskStopPct                           int
	SkillNames                            []string
	SkillSources                          []string // the plan's sources that give every run all their skills
	// memory: on when this instance has the memory mounts (the server rows `ao memory seed` makes); then a run needs the bindings it is given, and a project must be complete
	MemoryOn        bool
	Mode, Project   string
	MemoryMissing   []string // templated servers (memory) of this run whose token row does not exist
	ProvisionFailed []string
	Browser         bool     // the run's environment holds a browser (env_versions.browser)
	ImageMissing    []string // of the commands the image was checked for (ao.image_checks, by its digest), those it lacks; nil: none, or never checked
	StdioMissing    []string // stdio servers (a browser's MCP) that a filled slot of the project's workflow names and the environment's image does not carry (env_versions.tools): no run would be given them
}

func (h *Host) load(ctx context.Context, runKey string) (facts, error) {
	f := facts{SettingsHave: map[string]bool{}, DiskStopPct: 90}
	err := h.DB.QueryRow(ctx, `SELECT coalesce(gv.body_md, p.goals, ''), (p.id IS NULL OR EXISTS (SELECT 1 FROM ao.envs pe WHERE pe.project_id=p.id)), ev.image_ref, coalesce(ev.image_digest,''), hv.name, hv.path, hv.tree_sha256, hv.contract_ok_at IS NOT NULL, hv.manifest::text,
			pr.name, pr.auth, pr.base_url, coalesce(pr.module,''), pr.egress_hosts, e.name, ev.version, ev.egress, av.harness_name,
			EXISTS (SELECT 1 FROM ao.instruction_versions WHERE project_id IS NULL AND length(trim(body_md))>0), length(trim(av.instructions_md))>0, ev.browser,
			(SELECT ic.missing FROM ao.image_checks ic WHERE ic.digest=ev.image_digest),
			coalesce((SELECT slug FROM ao.projects WHERE kind='system'),'')
		FROM ao.runs r LEFT JOIN ao.projects p ON p.id=r.project_id LEFT JOIN ao.goals_versions gv ON gv.id=r.goals_version_id JOIN ao.env_versions ev ON ev.id=r.env_version_id JOIN ao.envs e ON e.id=ev.env_id JOIN ao.harness_versions hv ON hv.id=r.harness_version_id
		JOIN ao.providers pr ON pr.id=r.provider_id JOIN ao.agent_versions av ON av.id=r.agent_version_id WHERE r.run_key=$1`, runKey).
		Scan(&f.Goals, &f.ProjectEnv, &f.ImageRef, &f.Digest, &f.HarnessName, &f.HarnessPath, &f.HarnessTree, &f.ContractOK, &f.Manifest, &f.ProviderName, &f.ProviderAuth, &f.ProviderURL, &f.ProviderModule, &f.ProviderEgress, &f.EnvName, &f.EnvVersion, &f.Egress, &f.HarnessWanted, &f.HasCommon, &f.HasInstr, &f.Browser, &f.ImageMissing, &f.SystemSlug)
	if err != nil {
		return f, fmt.Errorf("readiness facts for %s: %w", runKey, err)
	}
	h.loadSettings(ctx, &f)
	f.Never, f.NeverErr = NeverHosts(ctx, h.DB)
	if err := h.loadMemory(ctx, runKey, &f); err != nil {
		return f, err
	}
	var runID int64
	if err := h.DB.QueryRow(ctx, `SELECT id FROM ao.runs WHERE run_key=$1`, runKey).Scan(&runID); err != nil {
		return f, err
	}
	plan, err := Plan(ctx, h.DB, runID)
	if err != nil {
		return f, err
	}
	f.SkillSources = plan.Sources
	if f.StdioMissing, err = StdioMissing(ctx, h.DB, runID); err != nil {
		return f, err
	}
	return f, h.loadSecretPaths(ctx, runKey, plan, &f)
}

// loadMemory reads what the run's memory, skills and project provisioning need to be ready: whether the instance has memory, the project's provisioning steps, and the skills its agent and
// project name. Which of the memory servers' tokens are missing is found where the run's servers are walked (loadSecretPaths), which also adds those tokens' vault entries to the secrets
// the run needs.
func (h *Host) loadMemory(ctx context.Context, runKey string, f *facts) error {
	if err := h.DB.QueryRow(ctx, `SELECT `+store.MemoryConnectedSQL+`, r.mode, coalesce(p.slug,''), `+store.RunSkillsSQL+`,
			coalesce((SELECT array_agg(pp.step||': '||pp.detail) FROM ao.project_provision pp WHERE pp.project_id=r.project_id AND pp.status<>'ok'), '{}')
		FROM ao.runs r JOIN ao.agent_versions av ON av.id=r.agent_version_id LEFT JOIN ao.projects p ON p.id=r.project_id WHERE r.run_key=$1`, runKey).
		Scan(&f.MemoryOn, &f.Mode, &f.Project, &f.SkillNames, &f.ProvisionFailed); err != nil {
		return err
	}
	if !f.MemoryOn || f.Mode == "brainstorm" {
		return nil
	}
	var steps int
	if err := h.DB.QueryRow(ctx, `SELECT count(*) FROM ao.project_provision pp JOIN ao.runs r ON r.project_id=pp.project_id WHERE r.run_key=$1 AND pp.status='ok'`, runKey).Scan(&steps); err != nil {
		return err
	}
	if steps < 2 && len(f.ProvisionFailed) == 0 && f.Project != "" {
		f.ProvisionFailed = []string{"creation has not run to the end"}
	}
	return nil
}

func (h *Host) loadSettings(ctx context.Context, f *facts) {
	for _, k := range append(append([]string{}, RequiredSettings...), "disk_stop_pct") {
		var raw []byte
		if h.DB.QueryRow(ctx, `SELECT value FROM ao.settings WHERE key=$1`, k).Scan(&raw) == nil {
			f.SettingsHave[k] = true
			if k == "disk_stop_pct" {
				json.Unmarshal(raw, &f.DiskStopPct)
			}
		}
	}
}

// loadSecretPaths lists the vault paths this run reads: its provider's key, the credential of every HTTP MCP server of its plan that the broker holds for it, and the tool credentials of
// its plan that it is given as files. Which of a server's credentials that is, is CredentialFor's decision, and which servers and files, the plan's (Plan): the same calls the broker's
// grant makes, so the check looks at the secrets the run will actually be given, and a missing vault entry is secret_missing before the start.
func (h *Host) loadSecretPaths(ctx context.Context, runKey string, plan environment.RunPlan, f *facts) error {
	var agent string
	if err := h.DB.QueryRow(ctx, `SELECT coalesce(array_agg(sr.bao_path), '{}') FROM ao.runs r JOIN ao.providers pr ON pr.id=r.provider_id JOIN ao.secret_refs sr ON sr.id=pr.secret_ref_id WHERE r.run_key=$1`, runKey).Scan(&f.SecretPaths); err != nil {
		return err
	}
	if err := h.DB.QueryRow(ctx, `SELECT a.name FROM ao.runs r JOIN ao.agents a ON a.id=r.agent_id WHERE r.run_key=$1`, runKey).Scan(&agent); err != nil {
		return err
	}
	if p := plan.Problem(environment.ProblemFiles); p != nil {
		return errors.New(p.Text)
	}
	var refs []int64 // in the order the paths were always listed: the files, then each server's credential and its Basic user
	for _, u := range plan.Files {
		refs = append(refs, u.Secret)
	}
	for _, t := range plan.Tools {
		if t.Kind != environment.KindHTTP {
			continue
		}
		ids, err := h.serverSecrets(ctx, t, agent, f)
		if err != nil {
			return err
		}
		refs = append(refs, ids...)
	}
	for i, id := range refs {
		var path string
		if err := h.DB.QueryRow(ctx, `SELECT bao_path FROM ao.secret_refs WHERE id=$1`, id).Scan(&path); err != nil {
			if i < len(plan.Files) {
				return fmt.Errorf("the environment's file %s: secret %d: %w", plan.Files[i].File, id, err)
			}
			return err
		}
		f.SecretPaths = append(f.SecretPaths, path)
	}
	return nil
}

// serverSecrets are the secret_refs rows the broker reads for one HTTP server of the run: the credential for the run's mode (CredentialFor) and, behind Basic, the user name, which is a secret
// of its own. A templated credential (memory) is the token of this run's project and agent, the same lookup the broker's grant makes; one whose row is missing is noted in f.MemoryMissing.
func (h *Host) serverSecrets(ctx context.Context, t environment.ToolUse, agent string, f *facts) ([]int64, error) {
	var strategy string
	var rw, ro, user *int64
	var credPath, credField *string
	if err := h.DB.QueryRow(ctx, `SELECT ro_strategy, rw_secret_ref_id, ro_secret_ref_id, CASE WHEN auth_scheme='basic' THEN user_secret_ref_id END, cred_path, cred_field FROM ao.mcp_servers WHERE id=$1 AND transport='http'`, t.ID).
		Scan(&strategy, &rw, &ro, &user, &credPath, &credField); err == pgx.ErrNoRows {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	if credPath != nil {
		ref, applies, err := TemplatedRef(ctx, h.DB, *credPath, *credField, f.Project, agent)
		if err != nil || !applies {
			return nil, err
		}
		if ref == nil {
			f.MemoryMissing = append(f.MemoryMissing, t.Name)
			return nil, nil
		}
		rw = ref
	}
	id := CredentialFor(f.Mode, strategy, rw, ro)
	if id == nil {
		return nil, nil
	}
	if user != nil {
		return []int64{*id, *user}, nil
	}
	return []int64{*id}, nil
}

// Check runs every Checked row and returns what it found. A probe that is not set is itself a configuration problem: a readiness check that silently skips a row is no check.
func (h *Host) Check(ctx context.Context, runKey string) (Report, error) {
	f, err := h.load(ctx, runKey)
	if err != nil {
		return Report{}, err
	}
	rep := Report{Ready: true, Problems: []Problem{}}
	for _, c := range h.checks() {
		rep.Checked = append(rep.Checked, c.code)
		if p := c.fn(ctx, f); p != nil {
			p.Code = c.code
			rep.Add(*p)
		}
	}
	return rep, nil
}

type check struct {
	code string
	fn   func(context.Context, facts) *Problem
}

func (h *Host) checks() []check {
	return []check{
		{"project_env_missing", h.projectEnv}, {"disk_full", h.disk}, {"vault_sealed", h.probe("vault_sealed", "The vault is sealed or does not answer", func(c context.Context) error { return call(h.P.VaultUnsealed, c) })},
		{"squid_down", h.probe("squid_down", "The egress proxy is down", func(c context.Context) error { return call(h.P.SquidUp, c) })},
		{"memory_down", h.probe("memory_down", "The memory service does not answer", func(c context.Context) error { return call(h.P.MemoryUp, c) })},
		{"broker_down", h.probe("broker_down", "The broker does not answer", func(c context.Context) error { return call(h.P.BrokerUp, c) })},
		{"project_goals_empty", h.goals}, {"instructions_missing", h.instructions}, {"common_rules_missing", h.common}, {"settings_missing", h.settings},
		{"memory_binding_missing", h.memoryBindings}, {"project_incomplete", h.projectComplete}, {"skills_missing", h.skillsPresent},
		{"secret_missing", h.secrets}, {"image_absent", h.image}, {"harness_tree_changed", h.tree}, {"harness_not_proven", h.proven}, {"provider_harness_pair", h.pair},
		{"provider_host_refused", h.providerHost},
		{"browser_profile_stale", h.browserProfile},
		{"stdio_server_not_in_image", h.stdioInImage},
		{"image_lacks_harness_needs", h.harnessNeeds},
	}
}

// errNotWired: a probe nobody set. It is a CONFIGURATION problem (the product is wired wrong), never "the thing will come back".
var errNotWired = fmt.Errorf("this check is not wired")

func call(fn func(context.Context) error, c context.Context) error {
	if fn == nil {
		return errNotWired
	}
	return fn(c)
}

// probe turns a failing probe into an ENVIRONMENT problem in words: the thing comes back by itself.
func (h *Host) probe(code, what string, fn func(context.Context) error) func(context.Context, facts) *Problem {
	return func(c context.Context, _ facts) *Problem {
		if err := fn(c); err != nil {
			if err == errNotWired {
				return &Problem{Class: Configuration, Text: what + ": the check is not wired in this build."}
			}
			return &Problem{Class: Environment, Text: what + " (" + cut.Keep(err.Error()) + "). The run is asked again by itself."}
		}
		return nil
	}
}

// memoryBindings: when the instance has memory, a run is given the memory servers (project, notebook, shared), each with the token its template names for this run, and a run that lacks one is
// refused in words (a run with a part missing would quietly have less memory than the agent's instructions assume).
func (h *Host) memoryBindings(_ context.Context, f facts) *Problem {
	if !f.MemoryOn || f.Mode == "brainstorm" || len(f.MemoryMissing) == 0 {
		return nil
	}
	var miss []string
	for _, n := range f.MemoryMissing {
		switch n {
		case "project_memory":
			miss = append(miss, "the project "+f.Project+" has no memory (run its creation again from the project page)")
		default:
			miss = append(miss, n+" has no token for this run (ao memory seed makes it)")
		}
	}
	return &Problem{Class: Configuration, Text: "Memory is not complete for this run: " + strings.Join(miss, "; ") + ". Then Re-run."}
}

// projectComplete: a project made by the New project dialog (or seeded) is complete only when every step of its creation ended well; a failed step is shown on the project page with its words and a
// retry.
func (h *Host) projectComplete(_ context.Context, f facts) *Problem {
	if !f.MemoryOn || f.Mode == "brainstorm" || f.Project == "" || len(f.ProvisionFailed) == 0 {
		return nil
	}
	return &Problem{Class: Configuration, Text: "The project " + f.Project + " is not complete: " + strings.Join(f.ProvisionFailed, "; ") + ". Open the project page and press Retry, then Re-run."}
}

// skillsPresent: every skill the agent or the project's environment names must be one its skill source can give now (the launcher's own resolver says), or the run would be
// told about a file it cannot read.
func (h *Host) skillsPresent(c context.Context, f facts) *Problem {
	if h.P.SkillsMissing == nil || len(f.SkillNames)+len(f.SkillSources) == 0 {
		return nil
	}
	miss, err := h.P.SkillsMissing(c, f.SkillNames, f.SkillSources)
	if err != nil {
		return &Problem{Class: Environment, Text: "The skill sources cannot be read (" + cut.Keep(err.Error()) + "). The run is asked again by itself."}
	}
	if len(miss) > 0 {
		return &Problem{Class: Configuration, Text: "Skills named in Config cannot be given to the run: " + strings.Join(miss, " ") + " Remove them from the agent's or the environment's skills, or add or fetch them on Resources → Skills, then Re-run."}
	}
	return nil
}

// stdioInImage: a stdio server is started by the harness INSIDE the run, so it exists only if the environment's image carries it. When the project's workflow names one (a filled slot) that the image does
// not, every run would be left without it and the step that needs it (the tester's browser) would fail late, in words that do not say why (run 4, R4-1). The first run of any role says it now, with where to fix it.
func (h *Host) stdioInImage(_ context.Context, f facts) *Problem {
	if len(f.StdioMissing) == 0 {
		return nil
	}
	where := "the project's Environment → Image page"
	if f.Project != "" {
		where = "the project's Environment → Image page (/projects/" + f.Project + "/environment/image)"
	}
	return &Problem{Class: Configuration, Text: fmt.Sprintf("The project's workflow uses %s, and the image of the environment %s (version %d) does not carry it, so no run is given it. Build the image on %s (Save and build), then Re-run.", strings.Join(f.StdioMissing, ", "), f.EnvName, f.EnvVersion, where)}
}

func (h *Host) projectEnv(_ context.Context, f facts) *Problem {
	if !f.ProjectEnv {
		return &Problem{Class: Configuration, Text: "The project has no environment. Give it one on the project's Environment tab, then Re-run."}
	}
	return nil
}

// providerHost: a run reaches its own provider's hosts (Q1: EgressHosts adds ProviderHosts to the env's list), so the one way the proxy refuses them is the never list, which the
// launcher holds every host of the list to (launcher.CheckHosts): Prepare would fail on every launch tick. The Model providers page refuses such a host when the provider is
// added; a never list changed later is caught here, before any container, in words that name the provider, its module and where the host comes from (TV-1, 2026-11-12: a
// refusal found only inside the container reads like a proxy fault). The harness keeps its own CONNECT check (harness/lib/common.sh), which proves the proxy lets the run through.
func (h *Host) providerHost(_ context.Context, f facts) *Problem {
	if f.NeverErr != nil {
		if !f.SettingsHave["egress_never_hosts"] {
			return nil // settings_missing says it: a missing never list stops every start
		}
		return &Problem{Class: Configuration, Text: "The never list (setting egress_never_hosts) cannot be read (" + cut.Keep(f.NeverErr.Error()) + "), so no run starts: the egress proxy's wall is not opened without it. Save it again in Settings → Limits, then Re-run."}
	}
	hosts := ProviderHosts(f.ProviderEgress, f.ProviderURL)
	if _, err := EgressHosts(f.Egress, f.Mode, hosts); err != nil { // the list the wall would write cannot be made: the start would fail at Prepare
		return &Problem{Class: Configuration, Text: fmt.Sprintf("The egress list of the environment %s (version %d) cannot be read (%s). Correct it in the environment, then Re-run.", f.EnvName, f.EnvVersion, cut.Keep(err.Error()))}
	}
	for _, x := range hosts {
		if n, hit := NeverHit(x, f.Never); hit {
			mod := "added by hand"
			if f.ProviderModule != "" {
				mod = "module " + f.ProviderModule
			}
			cover := ""
			if !sameHost(n, x) {
				cover = " (the entry " + n + " covers it)"
			}
			return &Problem{Class: Configuration, Text: fmt.Sprintf("The model provider %s (%s) needs %s, and the egress proxy is refusing it for this run: it is on the never list%s (Settings → Limits), which no run may reach. Remove it from the never list, or choose another provider in the agent's Settings; then Re-run.", f.ProviderName, mod, x, cover)}
		}
	}
	return nil
}

func (h *Host) disk(_ context.Context, f facts) *Problem {
	if h.P.DiskUsedPercent == nil {
		return &Problem{Class: Configuration, Text: "Disk usage is not measured: the check is not wired."}
	}
	used, err := h.P.DiskUsedPercent(h.RunDir)
	if err != nil {
		return &Problem{Class: Environment, Text: "Disk usage cannot be read (" + cut.Keep(err.Error()) + ")."}
	}
	if used >= f.DiskStopPct {
		return &Problem{Class: Environment, Text: fmt.Sprintf("The disk is %d%% full (the limit is %d%%). No new run starts until space is freed; the run then starts by itself.", used, f.DiskStopPct)}
	}
	return nil
}

func (h *Host) goals(_ context.Context, f facts) *Problem {
	if strings.TrimSpace(f.Goals) != "" {
		return nil
	}
	if f.Project != "" || f.SystemSlug == "" {
		return &Problem{Class: Configuration, Text: graph.GoalsGapText}
	}
	href := "/projects/" + f.SystemSlug + "/settings#goals"
	// the page is named in the words: a chat shows the text only, not the Fix link
	return &Problem{Class: Configuration, Fix: &Fix{Href: href, Label: "Open the system project's settings"},
		Text: "The system project (" + f.SystemSlug + ") has no goals written, and a run with no project of its own works for them, so it does not start. Write them under Goals on its settings page (" + href + ")."}
}

func (h *Host) instructions(_ context.Context, f facts) *Problem {
	if !f.HasInstr {
		return &Problem{Class: Configuration, Text: "The agent has no instructions. Write them in its tab, then Re-run."}
	}
	return nil
}

func (h *Host) common(_ context.Context, f facts) *Problem {
	if !f.HasCommon {
		return &Problem{Class: Configuration, Text: "The common rules for all agents are empty. Write them in Config, then Re-run."}
	}
	return nil
}

func (h *Host) settings(_ context.Context, f facts) *Problem {
	var miss []string
	for _, k := range RequiredSettings {
		if !f.SettingsHave[k] {
			miss = append(miss, k)
		}
	}
	if len(miss) > 0 {
		return &Problem{Class: Configuration, Text: "These settings have no value: " + strings.Join(miss, ", ") + ". Set them in Settings, then Re-run."}
	}
	return nil
}

func (h *Host) secrets(c context.Context, f facts) *Problem {
	for _, p := range f.SecretPaths {
		if h.P.SecretExists == nil {
			return &Problem{Class: Configuration, Text: "Secrets cannot be checked: the check is not wired."}
		}
		ok, err := h.P.SecretExists(c, p)
		if err != nil {
			return &Problem{Class: Environment, Text: "The vault could not be asked about " + p + " (" + cut.Keep(err.Error()) + ")."}
		}
		if !ok {
			return &Problem{Class: Configuration, Text: "The secret " + p + " is not in the vault. Add it in Settings, then Re-run."}
		}
	}
	return nil
}

func (h *Host) image(c context.Context, f facts) *Problem {
	if f.Digest == "" {
		return &Problem{Class: Configuration, Text: "The environment image " + f.ImageRef + " has no digest recorded: it was never pulled. Pull it from the environment's page."}
	}
	if h.P.ImagePresent == nil {
		return &Problem{Class: Configuration, Text: "Images cannot be checked: the check is not wired."}
	}
	img, err := contract.PinnedImage(f.ImageRef, f.Digest)
	if err != nil {
		return &Problem{Class: Configuration, Text: "The environment image " + f.ImageRef + " cannot be checked: " + err.Error() + ". Pin the image again on the environment's page."}
	}
	ok, err := h.P.ImagePresent(c, img)
	if err != nil || !ok {
		return &Problem{Class: Environment, Text: "The environment image " + f.ImageRef + " is not on this machine (pulling it failed or has not happened). It is tried again by itself."}
	}
	return nil
}

func (h *Host) tree(_ context.Context, f facts) *Problem {
	if h.P.TreeHash == nil {
		return &Problem{Class: Configuration, Text: "Harness trees cannot be checked: the check is not wired."}
	}
	got, err := h.P.TreeHash(f.HarnessPath)
	if err != nil {
		return &Problem{Class: Configuration, Text: "The harness " + f.HarnessName + " cannot be read at " + f.HarnessPath + " (" + cut.Keep(err.Error()) + ")."}
	}
	if got != f.HarnessTree {
		return &Problem{Class: Configuration, Text: "The files of harness " + f.HarnessName + " are not what was installed (the hash differs). Install it again with `ao harness install`."}
	}
	return nil
}

func (h *Host) proven(_ context.Context, f facts) *Problem {
	if !f.ContractOK {
		return &Problem{Class: Configuration, Text: "Harness " + f.HarnessName + " has not passed its contract test; agents cannot use it yet."}
	}
	return nil
}

// pair: the agent's harness must be the run's harness, and the harness must accept the provider's auth kind (design 8.1: pi bearer and none; claude anthropic_oauth and anthropic_key).
func (h *Host) pair(_ context.Context, f facts) *Problem {
	if f.HarnessWanted != f.HarnessName {
		return &Problem{Class: Configuration, Text: "The agent is set to harness " + f.HarnessWanted + " but the run has " + f.HarnessName + "."}
	}
	var m struct {
		Auth []string `json:"auth"`
	}
	if json.Unmarshal(f.Manifest, &m) != nil || len(m.Auth) == 0 {
		return nil // a harness whose manifest names no auth kinds accepts any (the fake)
	}
	for _, a := range m.Auth {
		if a == f.ProviderAuth {
			return nil
		}
	}
	return &Problem{Class: Configuration, Text: fmt.Sprintf("Harness %s cannot use provider %s: it accepts %s, the provider uses %s. Pick another provider or harness in the agent's Settings.", f.HarnessName, f.ProviderName, strings.Join(m.Auth, ", "), f.ProviderAuth)}
}

// browserProfile: a run in a browser environment is started under the browser's seccomp profile; a missing or stale one is a configuration problem, said in words, before the browser is
// asked to start under a profile that would fail in a way nobody can read. Other runs are not asked.
func (h *Host) browserProfile(ctx context.Context, f facts) *Problem {
	if !f.Browser {
		return nil
	}
	if err := call(h.P.BrowserProfile, ctx); err != nil {
		return &Problem{Class: Configuration, Text: "The browser's seccomp profile is missing or out of date (" + err.Error() + "). It is made again by `ao admin seccomp-browser` (the deploy does it)."}
	}
	return nil
}
