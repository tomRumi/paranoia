// Package integrations is the Integrations area of the app (design v3 M3): one page per kind of integration, each served by its service in pkg/service/integrations. The screens
// reach the database only through the services (ci/gates/screens-no-sql.sh): Deps holds no pool. Its pages: Credentials (§3.4), Model providers (§4.4), Code hosts (§5.4), Tool servers (§7.4) and Skill sources (§6.3).
package integrations

import (
	"bytes"
	"embed"
	"html/template"
	"net/http"
	"strings"

	svc "agent_orchestrator/pkg/service/integrations"
	"agent_orchestrator/web/core"
)

//go:embed templates/*.html
var tplFS embed.FS

// Deps are what the screens need: the shell and the services (cmd/ao serve wires the store and the broker into them).
type Deps struct {
	Core        *core.Server
	Credentials *svc.Credentials
	Providers   *svc.Providers
	// SignIns serves Sign in with Claude; nil: only a pasted token.
	SignIns     *svc.SignIns
	ToolServers *svc.ToolServers
	// SkillSources serves Skill sources; nil: the page is not registered.
	SkillSources *svc.SkillSources
	// LocalSkills saves a skill of the local source (the New skill form).
	LocalSkills *svc.LocalSkills
	// CodeHosts serves Code hosts and the project's pick of a host; nil: the pages are not registered.
	CodeHosts *svc.CodeHosts
	// Targets is what the Remove dialog of a project's target calls; nil: a target has no Remove here.
	Targets *svc.Targets
}

// S holds the screens.
type S struct {
	Deps
	tpl *template.Template
}

// Register adds the Integrations routes and makes their nav items live.
func Register(d Deps) *S {
	s := &S{Deps: d, tpl: template.Must(template.New("").Funcs(core.Funcs()).ParseFS(tplFS, "templates/*.html"))}
	m, a := d.Core.Mux, d.Core.Auth
	d.Core.LiveOwner("credentials", "/integrations/credentials") // the credentials are the owner's: a member sees no names (as on the project page)
	m.HandleFunc("GET /integrations/credentials", a(true, s.credentialsPage))
	m.HandleFunc("POST /integrations/credentials", a(false, s.credentialAdd))
	m.HandleFunc("POST /integrations/credentials/set", a(false, s.credentialSet))
	m.HandleFunc("POST /integrations/credentials/check", a(false, s.credentialCheck))
	m.HandleFunc("POST /integrations/credentials/remove", a(false, s.credentialRemove))
	m.HandleFunc("GET "+removePath, a(true, s.removeDialog))
	m.HandleFunc("POST "+removePath, a(false, s.removeGo))
	m.HandleFunc("POST /integrations/credentials/duplicate", a(false, s.credentialDuplicate))
	if d.Providers != nil {
		d.Core.Live("providers", providersPath) // a member sees the providers and their models (read only), as on Setup; no key is ever shown to anyone
		m.HandleFunc("GET /integrations/providers", a(true, s.providersPage))
		m.HandleFunc("POST /integrations/providers", a(false, s.providerAdd))
		m.HandleFunc("GET /integrations/providers/new", a(true, s.providerNew))
		m.HandleFunc("GET /integrations/providers/{name}", a(true, s.providerPage))
		m.HandleFunc("GET /integrations/providers/{name}/key", a(true, s.providerKeyPage))
		m.HandleFunc("POST /integrations/providers/{name}/key", a(false, s.providerKey))
		m.HandleFunc("POST /integrations/providers/{name}/check", a(false, s.providerCheck))
		m.HandleFunc("POST /integrations/providers/{name}/enabled", a(false, s.providerEnabled))
		m.HandleFunc("POST /integrations/providers/{name}/remove", a(false, s.providerRemove))
		m.HandleFunc("GET /integrations/providers/{name}/models", a(true, s.modelsPage))
		m.HandleFunc("POST /integrations/providers/{name}/models", a(false, s.modelsSave))
		m.HandleFunc("POST /integrations/providers/{name}/models/read", a(false, s.modelsRead))
		m.HandleFunc("POST /integrations/providers/{name}/models/add", a(false, s.modelsAdd))
		if d.SignIns != nil {
			s.signInRoutes(m, a)
		}
	}
	if d.ToolServers != nil {
		d.Core.Live("tool-servers", toolsPath)
		m.HandleFunc("GET /integrations/tools", a(true, s.toolsPage))
		m.HandleFunc("GET /integrations/tools/new", a(true, s.toolNewPage))
		m.HandleFunc("GET /integrations/tools/{name}", a(true, s.toolPage))
		m.HandleFunc("POST /integrations/tools", a(false, s.toolSave))
		m.HandleFunc("POST /integrations/tools/check", a(false, s.toolCheck))
		m.HandleFunc("POST /integrations/tools/remove", a(false, s.toolRemove))
		m.HandleFunc("POST /integrations/tools/connect", a(false, s.toolConnect))
		m.HandleFunc("POST /integrations/tools/connect-paste", a(false, s.toolConnectPaste))
		m.HandleFunc("GET "+oauthCallbackPath, a(true, s.oauthCallback))
	}
	if d.SkillSources != nil {
		d.Core.Live("skill-sources", skillsPath)
		m.HandleFunc("GET /integrations/skills", a(true, s.sourcesPage))
		m.HandleFunc("GET /integrations/skills/{source}", a(true, s.sourcePage))
		m.HandleFunc("GET /integrations/skills/{source}/{skill}", a(true, s.sourceSkillPage))
		m.HandleFunc("POST /integrations/skills", a(false, s.sourceAdd))
		m.HandleFunc("POST /integrations/skills/new", a(false, s.skillNew))
		m.HandleFunc("POST /integrations/skills/fetch", a(false, s.sourceFetch))
		m.HandleFunc("POST /integrations/skills/all", a(false, s.sourceAll))
		m.HandleFunc("POST /integrations/skills/remove", a(false, s.sourceRemove))
	}
	if d.CodeHosts != nil {
		d.Core.Live("code-hosts", hostsPath)
		m.HandleFunc("GET /integrations/code-hosts", a(true, s.hostsPage))
		m.HandleFunc("GET /integrations/code-hosts/{name}", a(true, s.hostPage))
		m.HandleFunc("POST /integrations/code-hosts", a(false, s.hostRegister))
		m.HandleFunc("POST /integrations/code-hosts/check", a(false, s.hostCheck))
		m.HandleFunc("POST /integrations/code-hosts/token", a(false, s.hostToken))
		m.HandleFunc("POST /integrations/code-hosts/remove", a(false, s.hostRemove))
		m.HandleFunc("GET /projects/{slug}/code-host", a(true, s.pickPage))
		m.HandleFunc("POST /projects/{slug}/code-host", a(false, s.pickSave))
		m.HandleFunc("POST /projects/{slug}/code-host/create", a(false, s.repoCreate))
		m.HandleFunc("POST /projects/{slug}/code-host/use-host", a(false, s.useHost))
		m.HandleFunc("POST /projects/{slug}/code-host/by-hand", a(false, s.byHand))
	}
	return s
}

func (s *S) body(name string, data any) template.HTML {
	var b bytes.Buffer
	if err := s.tpl.ExecuteTemplate(&b, name, data); err != nil {
		return template.HTML("<pre>template error: " + template.HTMLEscapeString(err.Error()) + "</pre>")
	}
	return template.HTML(b.String())
}

func (s *S) show(w http.ResponseWriter, r *http.Request, u *core.User, status int, title, tpl string, data map[string]any) {
	crumbs := []core.Crumb{{Label: "Resources"}, {Label: title}}
	if strings.HasPrefix(tpl, "provider_") || tpl == "provider" { // a page under Model providers
		crumbs = []core.Crumb{{Label: "Resources"}, {Label: "Models", Href: providersPath}, {Label: title}}
	}
	data["Title"], data["CanEdit"] = title, u.CanDecide()
	s.Core.Render(w, r, u, status, core.Page{Title: title, Crumbs: crumbs, Body: s.body(tpl, data)})
}
