package runs

// Context sources (R46 item 1): what the agent of a run had in its context, in the order it got it. (a) What AO gave it: the parts of /config/role.md (goals, common rules, the
// agent's and the project's instructions), /inbox/ready.md, history.md and delta.md, and the skills it mounted at /skills. (b) What the agent program loaded by itself: the one start
// line the harness writes (harness/lib/common.sh autoload_line). (c) The md and skill files the agent read, from the read tool calls of its log. Read only: every fact is already the
// run's (its row, its directory, its log); each row links to where the file is edited in AO, or to the file in the project's repository on its code host.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"agent_orchestrator/pkg/domain/config"
	domain "agent_orchestrator/pkg/domain/integrations"
	"agent_orchestrator/pkg/skills"
	"agent_orchestrator/pkg/store"
)

type sourceRow struct {
	Path, Owner, Size, Href, HrefLabel, Note string
}

// autoloadPrefix starts the harness's start line; each file follows as "PATH (N bytes)", separated by "; ".
const autoloadPrefix = "harness auto-load: "

var (
	autoloadItem = regexp.MustCompile(`^(.+) \((\d+) bytes\)$`)
	readPath     = regexp.MustCompile(`"(?:file_path|path)"\s*:\s*"([^"]+)"`)
)

// parseAutoload reads the harness's start line: the files it names with their sizes; ok is false for a line that is not one.
func parseAutoload(text string) (files []string, sizes []int64, ok bool) {
	rest, ok := strings.CutPrefix(text, autoloadPrefix)
	if !ok {
		return nil, nil, false
	}
	if strings.TrimSpace(rest) == "none" {
		return nil, nil, true
	}
	for _, it := range strings.Split(rest, "; ") {
		if m := autoloadItem.FindStringSubmatch(it); m != nil {
			n, _ := strconv.ParseInt(m[2], 10, 64)
			files, sizes = append(files, m[1]), append(sizes, n)
		}
	}
	return files, sizes, true
}

// readOf is the file a tool line read, when the line is a read tool call (Claude's Read, Pi's read, the fake's read) of an md file or of anything under /skills.
func readOf(text string) (string, bool) {
	name, args, _ := strings.Cut(strings.TrimPrefix(text, "helper: "), " ") // a helper's read is the run's too
	if !strings.EqualFold(name, "read") {
		return "", false
	}
	m := readPath.FindStringSubmatch(args)
	if m == nil {
		return "", false
	}
	p := m[1]
	if strings.HasSuffix(strings.ToLower(p), ".md") || strings.HasPrefix(p, "/skills/") || strings.HasPrefix(p, "/skills-new/") {
		return p, true
	}
	return "", false
}

func size(n int64) string {
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	return fmt.Sprintf("%.1f KB", float64(n)/1024)
}

func statSize(p string) string {
	if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() {
		return size(fi.Size())
	}
	return ""
}

// runFacts are what the context rows need of the run.
type runFacts struct {
	slug, agent, card, container, commit string
	goals, common, mine, project         string
	goalsV, commonV, agentV, projectV    int
	skills                               []string
	mounts                               map[string]mount // by mount name (what the run saw under /skills)
	code                                 repoPages
}

// mount is a skill as the launcher mounted it: its source and the commit the run recorded for that source (runs.skill_commits; the local source's also in skills_commit).
type mount struct{ source, name, commit string }

// mountsOf places the run's skill names the way the launcher did (cmd/ao skillMounts): ParseSkillName says the source, the mount name is the skill's own, the commit is the run's
// record for the source. A name that is not a skill name or has no recorded commit was not mounted and has no row.
func mountsOf(names []string, localCommit string, commits map[string]string) map[string]mount {
	out := map[string]mount{}
	for _, n := range names {
		src, skill, err := domain.ParseSkillName(n)
		if err != nil {
			continue
		}
		c := commits[src]
		if c == "" && src == domain.LocalSource {
			c = localCommit
		}
		if c != "" {
			out[skill] = mount{source: src, name: skill, commit: c}
		}
	}
	return out
}

// repoPages is where people open the files of the project's repository: the code host's web address and its module's rule (a project on a code host), or the setting forgejo_url
// for a Forgejo connector configured by hand; web "" = no link.
type repoPages struct {
	web, repo, module string
	host              domain.HostConfig
}

// handForgejo is the rule of a Forgejo connector configured by hand (no code host row describes it): its repository's pages at the setting forgejo_url.
var handForgejo = domain.HostConfig{Title: "Forgejo", BrowsePath: "/{repo}/src/branch/{branch}/{path}"}

func (r *R) facts(ctx context.Context, id int64) (*runFacts, error) {
	var f runFacts
	var gv, cv, pv *int
	var hostCfg, kept []byte
	var onHost, byHand bool
	err := r.DB.QueryRow(ctx, `SELECT coalesce(p.slug,''), a.name, coalesce(p.prefix||'-'||c.no,''), r.container_name, coalesce(r.skills_commit,''),
			coalesce(h.web_url,''), coalesce(h.host_config,'{}'), coalesce(h.module,''), coalesce(p.repo, CASE WHEN p.connector='forgejo' THEN p.connector_config->>'repo' END, ''),
			h.id IS NOT NULL, coalesce(p.code_host_id IS NULL AND p.connector='forgejo', false),
			coalesce(gvv.body_md, p.goals, ''), coalesce(cvv.body_md,''), av.instructions_md, coalesce(pvv.body_md,''), gvv.version, cvv.version, av.version, pvv.version,
			`+store.RunSkillsSQL+`, r.skill_commits
		FROM ao.runs r JOIN ao.agents a ON a.id=r.agent_id JOIN ao.agent_versions av ON av.id=r.agent_version_id LEFT JOIN ao.projects p ON p.id=r.project_id LEFT JOIN ao.cards c ON c.id=r.card_id
		LEFT JOIN ao.code_hosts h ON h.id=p.code_host_id
		LEFT JOIN ao.goals_versions gvv ON gvv.id=r.goals_version_id LEFT JOIN ao.instruction_versions cvv ON cvv.id=r.common_version_id LEFT JOIN ao.instruction_versions pvv ON pvv.id=r.project_instr_ver_id
		WHERE r.id=$1`, id).Scan(&f.slug, &f.agent, &f.card, &f.container, &f.commit, &f.code.web, &hostCfg, &f.code.module, &f.code.repo, &onHost, &byHand,
		&f.goals, &f.common, &f.mine, &f.project, &gv, &cv, &f.agentV, &pv, &f.skills, &kept)
	if err != nil {
		return nil, err
	}
	var commits map[string]string
	if len(kept) > 0 {
		if err := json.Unmarshal(kept, &commits); err != nil {
			return nil, fmt.Errorf("run %d: skill_commits is not a map of commits: %w", id, err)
		}
	}
	f.mounts = mountsOf(f.skills, f.commit, commits)
	for p, v := range map[*int]*int{&f.goalsV: gv, &f.commonV: cv, &f.projectV: pv} {
		if v != nil {
			*p = *v
		}
	}
	switch {
	case onHost:
		err = json.Unmarshal(hostCfg, &f.code.host)
	case byHand:
		f.code.host, f.code.module = handForgejo, "forgejo"
		f.code.web, err = store.Get(ctx, r.DB, config.ForgejoURL)
	}
	return &f, err
}

// link is where a file of the run is edited: AO's own editor for a skill, the project's repository on its code host (the card's branch) for a file of /work; "" for any other.
func (r *R) link(f *runFacts, path string) (href, label string) {
	if rest, ok := strings.CutPrefix(path, "/skills/"); ok {
		if name, _, _ := strings.Cut(rest, "/"); name != "" {
			if m, ok := f.mounts[name]; ok && m.source != domain.LocalSource {
				return "/integrations/skills/" + m.source, "source in AO" // a git source's skills are edited in their repository
			}
			return "/skills/" + name, "edit in AO"
		}
	}
	if rel, ok := strings.CutPrefix(path, "/work/"); ok && f.code.web != "" && f.code.repo != "" {
		branch := "main"
		if f.card != "" {
			branch = "card/" + f.card
		}
		return f.code.host.FileURL(f.code.web, f.code.repo, branch, rel), f.code.host.Kind(f.code.module)
	}
	return "", ""
}

// sizeOf is the size of a file of the run that AO can read as it was given: AO's own files in the run's directory, and a skill at the run's commit. A file of /work changes after the
// run, so its size is not claimed.
func (r *R) sizeOf(f *runFacts, path string) string {
	switch {
	case strings.HasPrefix(path, "/config/") || strings.HasPrefix(path, "/inbox/"):
		return statSize(filepath.Join(r.RunDir, f.container, filepath.FromSlash(strings.TrimPrefix(path, "/"))))
	case strings.HasPrefix(path, "/skills/") && r.SkillsExport != "":
		rest := strings.TrimPrefix(path, "/skills/")
		name, _, _ := strings.Cut(rest, "/")
		if m, ok := f.mounts[name]; ok {
			return statSize(filepath.Join(skills.ExportDir(r.SkillsExport, m.source, m.commit), filepath.FromSlash(rest)))
		}
	}
	return ""
}

// wholeFiles are the inbox files the lines of history.md and delta.md name (pkg/render whole.go).
func (r *R) wholeFiles(f *runFacts) []string {
	var out []string
	for _, kind := range []string{"report-*", "run-*", "history-*", "criterion-*"} {
		found, _ := filepath.Glob(filepath.Join(r.RunDir, f.container, "inbox", kind+".md"))
		for _, p := range found {
			out = append(out, "/inbox/"+filepath.Base(p))
		}
	}
	return out
}

// contextSources is the run's context rows, in load order.
func (r *R) contextSources(ctx context.Context, id int64) ([]sourceRow, error) {
	f, err := r.facts(ctx, id)
	if err != nil {
		return nil, err
	}
	var out []sourceRow
	part := func(title, body string, ver int, href string) {
		if b := strings.TrimSpace(body); b != "" {
			note := ""
			if ver > 0 {
				note = "v" + strconv.Itoa(ver)
			}
			out = append(out, sourceRow{Path: "/config/role.md · " + title, Owner: "AO", Size: size(int64(len(b))), Href: href, HrefLabel: "edit in AO", Note: note})
		}
	}
	part("Project goals", f.goals, f.goalsV, "/projects/"+f.slug+"/settings")
	part("Common rules", f.common, f.commonV, "/agents/common")
	part("Agent instructions ("+f.agent+")", f.mine, f.agentV, "/agents/"+f.agent+"/instructions")
	part("Project instructions", f.project, f.projectV, "/projects/"+f.slug+"/instructions")
	for _, p := range append([]string{"/inbox/ready.md", "/inbox/history.md", "/inbox/delta.md"}, r.wholeFiles(f)...) {
		if s := r.sizeOf(f, p); s != "" {
			out = append(out, sourceRow{Path: p, Owner: "AO", Size: s, Note: "written for this run"})
		}
	}
	seen := map[string]bool{}
	for _, n := range f.skills {
		_, skill, _ := domain.ParseSkillName(n)
		m, ok := f.mounts[skill]
		if !ok || seen[skill] {
			continue
		}
		seen[skill] = true
		p := "/skills/" + skill + "/SKILL.md"
		href, label := r.link(f, p)
		note := "mounted at commit " + m.commit[:min(12, len(m.commit))]
		if m.source != domain.LocalSource {
			note = "mounted from source " + m.source + " at commit " + m.commit[:min(12, len(m.commit))]
		}
		out = append(out, sourceRow{Path: p, Owner: "AO", Size: r.sizeOf(f, p), Href: href, HrefLabel: label, Note: note})
	}
	rows, err := r.DB.Query(ctx, `SELECT seq, kind, text FROM ao.log_lines WHERE run_id=$1 AND ((kind='sys' AND text LIKE 'harness auto-load:%') OR (kind='tool' AND (text ILIKE 'read %' OR text ILIKE 'helper: read %'))) ORDER BY seq LIMIT 1000`, id)
	if err != nil {
		return out, err
	}
	var lines []Line
	for rows.Next() {
		var l Line
		if rows.Scan(&l.Seq, &l.Kind, &l.Text) == nil {
			lines = append(lines, l)
		}
	}
	rows.Close()
	r.logs().CleanLines(ctx, id, lines)
	harness := false
	var reads []sourceRow
	read := map[string]bool{}
	for _, l := range lines {
		if files, sizes, ok := parseAutoload(l.Text); ok && l.Kind == "sys" && !harness {
			harness = true
			for i, p := range files {
				href, label := r.link(f, p)
				out = append(out, sourceRow{Path: p, Owner: "harness", Size: size(sizes[i]), Href: href, HrefLabel: label, Note: "loaded by the agent program at its start"})
			}
			if len(files) == 0 {
				out = append(out, sourceRow{Path: "none", Owner: "harness", Note: "the agent program loaded no instruction file of its own"})
			}
			continue
		}
		if p, ok := readOf(l.Text); ok && l.Kind == "tool" && !read[p] {
			read[p] = true
			href, label := r.link(f, p)
			reads = append(reads, sourceRow{Path: p, Owner: "agent-read", Size: r.sizeOf(f, p), Href: href, HrefLabel: label})
		}
	}
	if !harness {
		out = append(out, sourceRow{Path: "not reported", Owner: "harness", Note: "this harness writes no start line naming the files it loads by itself"})
	}
	return append(out, reads...), nil
}
