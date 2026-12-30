package configexport

// The shape of the files, as Import reads them. Export writes them with the queries in configexport.go; the round trip test (config-backend) holds the two together.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"agent_orchestrator/pkg/domain/integrations"
)

type SecretRef struct {
	Name          string `json:"name"`
	Path          string `json:"path"`
	Field         string `json:"field"`
	ConnectorOnly bool   `json:"connector_only"`
	Kind          string `json:"kind,omitempty"`  // the credential's class (migration 0725); "" in an export from before it: the import's trigger classes it by path
	Label         string `json:"label,omitempty"` // what pages show; "" = the name
}

// SkillSource is a git skill source (migration 0729): its address, branch and credential by name; nil = a public repository. Never a token, nor what was fetched.
type SkillSource struct {
	Name       string  `json:"name"`
	URL        string  `json:"url"`
	Ref        string  `json:"ref"`
	Credential *string `json:"credential"`
	AllSkills  bool    `json:"all_skills,omitempty"` // the switch "Every run gets all its skills" (migration 0748); the file may also hold the local source, for this alone
}

// CodeHost is a registered code host (migration 0730): its module, addresses, the module's host_config as it was registered, and its bot token and webhook secret by name
// (nil = none yet). Never a token, nor what its last check said.
type CodeHost struct {
	Module        string          `json:"module"`
	WebURL        string          `json:"web_url"`
	APIURL        string          `json:"api_url"`
	Bundled       bool            `json:"bundled"`
	HostConfig    json.RawMessage `json:"host_config"`
	Token         *string         `json:"token"`
	WebhookSecret *string         `json:"webhook_secret"`
}

// Seed (in Text, AgentVersion, Workflow): the version is the seed's own (configexport bySeed); the import writes it as the seed's again (R29 b).
type Text struct {
	Text string `json:"text"`
	Seed bool   `json:"seed"`
}

type Provider struct {
	Wire    string  `json:"wire"`
	BaseURL string  `json:"base_url"`
	Auth    string  `json:"auth"`
	Secret  *string `json:"secret"`
	Note    string  `json:"note"`
	Enabled bool    `json:"enabled"`
	// Module is the provider module the row was added with (migration 0726); nil = added by hand. ModuleConfig is its non-secret settings; nil (an export from before 0726) = {}.
	Module       *string         `json:"module,omitempty"`
	ModuleConfig json.RawMessage `json:"module_config,omitempty"`
	// EgressHosts is what a run of the provider may reach besides its environment's (migration 0728); nil (null, or an export from before 0728) = its base URL's host.
	EgressHosts []string `json:"egress_hosts,omitempty"`
}

type Model struct {
	Model           string `json:"model"`
	ContextTokens   *int   `json:"context_tokens"`
	MaxOutputTokens *int   `json:"max_output_tokens"`
	Vision          bool   `json:"vision"`
	Enabled         bool   `json:"enabled"`
}

type Agent struct {
	RoleSummary string        `json:"role_summary"`
	MoveRole    string        `json:"move_role"`
	SessionMode string        `json:"session_mode"`
	Archived    bool          `json:"archived"`
	Version     *AgentVersion `json:"version"`
}

type AgentVersion struct {
	Instructions  string          `json:"instructions"`
	Provider      string          `json:"provider"`
	Model         string          `json:"model"`
	ModelFamily   string          `json:"model_family,omitempty"` // "Latest <family>" (migration 0750); written only when set, so an export without one still imports into an older app
	SubagentModel *string         `json:"subagent_model"`
	Effort        string          `json:"effort"`
	Harness       string          `json:"harness"`
	DefaultEnv    *string         `json:"default_env"`
	MaxTurns      *int            `json:"max_turns"`
	Skills        []string        `json:"skills"`
	SkillWrite    bool            `json:"skill_write"`
	Permissions   json.RawMessage `json:"permissions"` // the agent's permission matrix as stored (pkg/contract Perms)
	// The agent's reach (migration 0746): open web access, the owner's acceptance of the token exposure, no tool servers.
	OpenWeb             bool `json:"open_web"`
	AcceptTokenExposure bool `json:"accept_token_exposure"`
	NoToolServers       bool `json:"no_tool_servers"`
	Browser             bool `json:"browser"`
	Seed                bool `json:"seed"`
}

type ToolClass struct {
	Class       string `json:"class"`
	Description string `json:"description"`
	// OwnerClass: the owner classed the tool (mcp_tools.owner_class), as opposed to the class it was first seen with from the back end's hint; an attended run treats only an owner-classed read as a read.
	OwnerClass bool `json:"owner_class"`
}

// MCPServer is a server a person saved (only those are exported).
type MCPServer struct {
	Transport    string               `json:"transport"`
	URL          *string              `json:"url"`
	Command      []string             `json:"command"`
	RWSecret     *string              `json:"rw_secret"`
	ROSecret     *string              `json:"ro_secret"`
	UserSecret   *string              `json:"user_secret"`
	ROStrategy   string               `json:"ro_strategy"`
	RequireTools []string             `json:"require_tools"`
	AuthScheme   string               `json:"auth_scheme"`
	Probe        []string             `json:"probe"`
	Tools        []string             `json:"tools"`
	CredPath     *string              `json:"cred_path"`
	CredField    *string              `json:"cred_field"`
	OAuthAuthURL string               `json:"oauth_auth_url"` // sign-in OAuth refresh token: the provider's authorization page (migration 0745); "" in an older export
	OAuthScopes  string               `json:"oauth_scopes"`
	AllRuns      bool                 `json:"all_runs"`
	Keeps        bool                 `json:"keeps"`
	Note         string               `json:"note"`
	Agent        *string              `json:"agent"`
	Project      *string              `json:"project"` // the project whose own server it is (migration 0727); null = every project's
	ToolClasses  map[string]ToolClass `json:"tool_classes"`
	Seed         bool                 `json:"seed"`                   // the seed wrote the row (configexport.go, the mcp query); the import writes it as the seed's again
	SSHCommands  []string             `json:"ssh_commands,omitempty"` // the SSH server's list of allowed commands (migration 0771); none = any command
}

type Env struct {
	Description string      `json:"description"`
	Kind        string      `json:"kind"`
	Project     *string     `json:"project"`
	Version     *EnvVersion `json:"version"`
}

type EnvVersion struct {
	ImageRef       string            `json:"image_ref"`
	ImageDigest    *string           `json:"image_digest"`
	Tools          json.RawMessage   `json:"tools"`
	Egress         json.RawMessage   `json:"egress"`
	Memory         string            `json:"memory"`
	CPUs           json.Number       `json:"cpus"`
	Pids           int               `json:"pids"`
	Shm            *string           `json:"shm"`
	RetiredStateMB *int              `json:"state_max_mb,omitempty"` // retired (PAR-30): an older export has it, the import reads and drops it
	Browser        bool              `json:"browser"`
	AllowDangerous bool              `json:"allow_dangerous"`
	MCPServers     []string          `json:"mcp_servers"`
	Secrets        []json.RawMessage `json:"secrets"` // each a secret file of the env: the row's keys, with "secret" (a secret ref's name) for its secret_ref_id
	// Skills and Slots: the project's skills and slot answers (migration 0731), slots by server name or "none". nil Slots: an export from before 0731, which has them on the project.
	Skills []string          `json:"skills"`
	Slots  map[string]string `json:"slots"`
	// CacheFolders and CacheCommand: the shared build cache (migration 0757); an older export has neither.
	CacheFolders []string `json:"cache_folders"`
	CacheCommand string   `json:"cache_command"`
}

// Targets is projects/<slug>/targets.json: the project's live targets, each reached by an MCP server of the export (by name).
type Targets struct {
	Targets []Target `json:"targets"`
}

type Target struct {
	Name      string `json:"name"`
	Server    string `json:"server"`
	MayChange bool   `json:"may_change"`
}

type Workflow struct {
	Name     string          `json:"name"`
	Template *string         `json:"template,omitempty"` // a project's own workflow: the template it was copied from
	Graph    json.RawMessage `json:"graph"`
	Seed     bool            `json:"seed"`
}

type Project struct {
	Prefix          string          `json:"prefix"`
	Kind            string          `json:"kind"`
	Description     string          `json:"description"`
	Goals           string          `json:"goals"`
	Connector       *string         `json:"connector"`
	ConnectorConfig json.RawMessage `json:"connector_config"`
	Active          bool            `json:"active"`
	MaxAgents       int             `json:"max_agents"`
	ReviewRounds    int             `json:"review_rounds"`
	WipLimit        int             `json:"wip_limit"`
	SharedPlaces    string          `json:"shared_places,omitempty"`
	Skills          []string        `json:"skills,omitempty"` // an export from before migration 0731 only: since then on the env (EnvVersion.Skills)
	Archived        bool            `json:"archived"`
	Evidence        json.RawMessage `json:"evidence"`
	MCPSlots        map[string]any  `json:"mcp_slots,omitempty"` // an export from before 0731 only (slot -> server name): since then EnvVersion.Slots
	// CodeHost and Repo: the code host the project's connector is built from and the repository on it (migration 0730); nil = configured by hand (connector_config).
	CodeHost *string `json:"code_host,omitempty"`
	Repo     *string `json:"repo,omitempty"`
}

// ProjectFiles are the files of one project folder.
type ProjectFiles struct {
	Settings *Project
	Workflow *Workflow
	Rules    *Text
	Image    *Image
	Targets  *Targets
}

type Image struct {
	Stack         string   `json:"stack,omitempty"`     // the shipped stack the recipe starts from ("" a whole recipe, migration 0734)
	StackSHA      string   `json:"stack_sha,omitempty"` // the stack's text it was saved with: a build on another release's text makes a new version that says so
	Containerfile string   `json:"containerfile"`
	BuildHosts    []string `json:"build_hosts"`
	Bases         []string `json:"bases"`
}

// Config is a whole export, read back.
type Config struct {
	Settings  map[string]json.RawMessage
	Secrets   []SecretRef
	Sources   []SkillSource // skill-sources.json: the git skill sources
	CodeHosts map[string]*CodeHost
	Rules     *Text
	Providers map[string]*Provider
	Models    map[string][]Model
	Agents    map[string]*Agent
	MCP       map[string]*MCPServer
	Envs      map[string]*Env
	Workflows map[string]*Workflow
	Projects  map[string]*ProjectFiles
	Skills    map[string]string // the skills reference; not loaded into the database (cmd/ao restoreSkills clones it)
}

// projectFiles are the files of a project folder: each makes its place in the project's files and gives it to be read.
var projectFiles = map[string]func(*ProjectFiles) any{
	"settings.json": func(p *ProjectFiles) any { p.Settings = &Project{}; return p.Settings },
	"workflow.json": func(p *ProjectFiles) any { p.Workflow = &Workflow{}; return p.Workflow },
	"rules.json":    func(p *ProjectFiles) any { p.Rules = &Text{}; return p.Rules },
	"image.json":    func(p *ProjectFiles) any { p.Image = &Image{}; return p.Image },
	"targets.json":  func(p *ProjectFiles) any { p.Targets = &Targets{}; return p.Targets },
}

// Parse reads the files of an export strictly: an unknown path or key is an error, so a file edited by hand with a typo is refused in words instead of being half read.
func Parse(files map[string][]byte) (*Config, error) {
	c := &Config{Providers: map[string]*Provider{}, Models: map[string][]Model{}, Agents: map[string]*Agent{}, MCP: map[string]*MCPServer{}, Envs: map[string]*Env{},
		Workflows: map[string]*Workflow{}, Projects: map[string]*ProjectFiles{}, CodeHosts: map[string]*CodeHost{}}
	proj := func(slug string) *ProjectFiles {
		if c.Projects[slug] == nil {
			c.Projects[slug] = &ProjectFiles{}
		}
		return c.Projects[slug]
	}
	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		parts := strings.Split(p, "/")
		name := strings.TrimSuffix(parts[len(parts)-1], ".json")
		var dst any
		switch {
		case p == "settings.json":
			dst = &c.Settings
		case p == "secret-refs.json":
			dst = &c.Secrets
		case p == "skill-sources.json":
			dst = &c.Sources
		case p == "rules.json":
			dst = &c.Rules
		case p == "skills.json":
			dst = &c.Skills
		case len(parts) == 3 && parts[0] == "providers" && parts[2] == "provider.json":
			c.Providers[parts[1]] = &Provider{}
			dst = c.Providers[parts[1]]
		case len(parts) == 3 && parts[0] == "providers" && parts[2] == "models.json":
			var m []Model
			if err := strict(files[p], &m); err != nil {
				return nil, fmt.Errorf("%s: %w", p, err)
			}
			c.Models[parts[1]] = m
			continue
		case len(parts) == 2 && parts[0] == "agents":
			c.Agents[name] = &Agent{}
			dst = c.Agents[name]
		case len(parts) == 2 && parts[0] == "mcp":
			c.MCP[name] = &MCPServer{}
			dst = c.MCP[name]
		case len(parts) == 2 && parts[0] == "code-hosts":
			c.CodeHosts[name] = &CodeHost{}
			dst = c.CodeHosts[name]
		case len(parts) == 2 && parts[0] == "envs":
			c.Envs[name] = &Env{}
			dst = c.Envs[name]
		case len(parts) == 2 && parts[0] == "workflows":
			c.Workflows[name] = &Workflow{}
			dst = c.Workflows[name]
		case len(parts) == 3 && parts[0] == "projects" && projectFiles[parts[2]] != nil:
			dst = projectFiles[parts[2]](proj(parts[1]))
		default:
			return nil, fmt.Errorf("%s is not a file of the config repository", p)
		}
		if err := strict(files[p], dst); err != nil {
			return nil, fmt.Errorf("%s: %w", p, err)
		}
	}
	if err := c.commandLists(); err != nil {
		return nil, err
	}
	if err := c.projectsComplete(); err != nil {
		return nil, err
	}
	return c, nil
}

// commandLists holds an SSH server's list to its address: the listed address and no list would read as any command.
func (c *Config) commandLists() error {
	for name, m := range c.MCP {
		listed := m.URL != nil && *m.URL == integrations.BuiltinSSHListed
		if listed != (m.SSHCommands != nil) {
			return fmt.Errorf("mcp/%s.json: the address %s and a list of ssh_commands go together", name, integrations.BuiltinSSHListed)
		}
		if listed {
			if err := integrations.CheckCommandList(m.SSHCommands); err != nil {
				return fmt.Errorf("mcp/%s.json: %w", name, err)
			}
		}
	}
	return nil
}

// projectsComplete refuses a project folder without its settings, and a project that names a code host without a repository or the other way round.
func (c *Config) projectsComplete() error {
	for slug, pf := range c.Projects {
		if pf.Settings == nil {
			return fmt.Errorf("projects/%s has no settings.json", slug)
		}
		if (pf.Settings.CodeHost == nil) != (pf.Settings.Repo == nil) {
			return fmt.Errorf("projects/%s/settings.json: code_host and repo go together (a project on a code host names both, one configured by hand neither)", slug)
		}
	}
	return nil
}

func strict(b []byte, dst any) error {
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	d.UseNumber()
	return d.Decode(dst)
}
