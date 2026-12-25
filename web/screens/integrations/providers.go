package integrations

// Resources → Models (design v3 M3 §4.4-4.5, D-7): the providers agents run on, added from an installed provider module with one of its sign-in options, their
// key or token (write-only: read from the POST body only and handed to the service, which hands it to the broker; never put in the page, a redirect, the history or a log),
// their check, their models (the page that was Setup's /providers/{name}/models), and what a run of each may reach. The words say plainly, by sign-in kind, whether the agent can read what its run
// is given, and for the Claude subscription (Max) token that Anthropic does not allow it to be proxied.

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"agent_orchestrator/pkg/contract"
	domain "agent_orchestrator/pkg/domain/integrations"
	svc "agent_orchestrator/pkg/service/integrations"
	"agent_orchestrator/web/core"
)

const providersPath = "/integrations/providers"

type pairVM struct {
	Harness, Version string
	Proven           bool
}

type providerVM struct {
	Name, Title, Module, Href     string
	ByHand, Test, Enabled, OAuth  bool
	Auth, SignIn, KeyWords, HowTo string
	NoKey, KeySet                 bool
	KeyName, KeyUpdated, KeyUsed  string
	KeyVersion                    int
	Check                         checkVM
	Models, ModelsOn              int
	Pairs                         []pairVM
	Agents                        []useVM
	Hosts                         []string
	Wire, BaseURL, Note           string
	CanSignIn                     bool
	RefusedRun                    int64  // the run the provider refused since its key was last written (0: none)
	RefusedWords                  string // "refused by <provider> at <time> UTC"
}

type optionVM struct {
	Kind, Label, HowTo, Words, CheckWords string
	Default, NoKey, SignIn                bool
}

type moduleVM struct {
	Name, Title, Docs, Refused string
	Test                       bool
	Harnesses, Hosts           []string
	Options                    []optionVM
}

// signInWords is the sign-in kind in words, for a provider whose module does not answer (or one added by hand).
func signInWords(k domain.AuthKind) string {
	switch k {
	case domain.AuthAnthropicOAuth:
		return "Claude subscription (Max) token"
	case domain.AuthAnthropicKey:
		return "Anthropic API key (billed per token)"
	case domain.AuthBearer:
		return "API key"
	}
	return "No key"
}

func signInCheckWords(c string) string {
	switch c {
	case "format":
		return "Save and check looks at the form of the token only: nothing is sent anywhere. A run's start proves it."
	case "call":
		return "Save and check asks the provider whether it accepts the key."
	}
	return "Nothing to check."
}

func providerOf(p domain.Provider, mods map[string]domain.ProviderModule, agents []domain.Use) providerVM {
	v := providerVM{Name: p.Name, Title: p.Title, Module: p.Module, Href: providersPath + "/" + p.Name, ByHand: p.Module == "", Enabled: p.Enabled, OAuth: p.Auth == domain.AuthAnthropicOAuth,
		Auth: string(p.Auth), SignIn: signInWords(p.Auth), NoKey: p.Auth == domain.AuthNone, Wire: p.Wire, BaseURL: p.BaseURL, Note: p.Note, Hosts: p.Hosts()}
	opt := domain.AuthOption{Kind: p.Auth, Proxy: "possible"}
	if m, ok := mods[p.Module]; ok && m.Err == "" {
		v.Test = m.Manifest.Test
		if o, ok := m.Manifest.AuthOption(p.Auth); ok {
			opt, v.SignIn, v.HowTo, v.CanSignIn = o, o.Label, o.HowTo, o.SignIn != nil
		}
	}
	v.KeyWords = opt.KeyWords()
	if v.Title == "" {
		v.Title = map[bool]string{true: "Added by hand", false: "Module " + p.Module}[v.ByHand]
	}
	if p.Key != nil {
		v.KeyName, v.KeyVersion, v.KeySet = p.Key.Name, p.Key.Value.Version, p.Key.Value.Version > 0
		if !p.Key.Value.UpdatedAt.IsZero() {
			v.KeyUpdated = p.Key.Value.UpdatedAt.UTC().Format("2006-01-02 15:04") + " UTC"
		}
		if !p.Key.Value.LastUsedAt.IsZero() {
			v.KeyUsed = p.Key.Value.LastUsedAt.UTC().Format("2006-01-02 15:04") + " UTC by " + p.Key.Value.LastUsedBy
		}
	}
	v.Check = checkOf(domain.KindProvider, p.Name, p.LastCheck)
	if r := p.Refused; r.Run != 0 && (p.Key == nil || r.At.After(p.Key.Value.UpdatedAt)) { // a key written after the refusal is a new key: the refusal is not its
		v.RefusedRun, v.RefusedWords = r.Run, "refused by "+p.Name+" at "+r.At.UTC().Format("2006-01-02 15:04")+" UTC"
	}
	for _, m := range p.Models {
		v.Models++
		if m.Enabled {
			v.ModelsOn++
		}
	}
	for _, x := range p.Pairs {
		v.Pairs = append(v.Pairs, pairVM{x.Harness, x.Version, x.Proven})
	}
	for _, u := range agents {
		v.Agents = append(v.Agents, useVM{"agent " + u.Name, u.Href})
	}
	return v
}

func moduleOf(m domain.ProviderModule, refused string) moduleVM {
	v := moduleVM{Name: m.Name, Title: m.Manifest.Title, Docs: m.Manifest.Docs, Test: m.Manifest.Test, Harnesses: m.Manifest.Harnesses, Hosts: m.Manifest.Hosts(), Refused: refused}
	if v.Title == "" {
		v.Title = m.Name
	}
	for _, o := range m.Manifest.Auth {
		v.Options = append(v.Options, optionVM{Kind: string(o.Kind), Label: o.Label, HowTo: o.HowTo, Words: o.KeyWords(), CheckWords: signInCheckWords(o.Check), Default: o.Default, NoKey: o.Kind == domain.AuthNone, SignIn: o.SignIn != nil})
	}
	return v
}

// modules is the installed provider modules by name, with the words to show when the broker cannot list them.
func (s *S) modules(r *http.Request) (map[string]domain.ProviderModule, []domain.ProviderModule, string) {
	ms, err := s.Providers.Modules(r.Context())
	if err != nil {
		return nil, nil, "The installed provider modules cannot be listed now: " + strings.TrimSuffix(err.Error(), ".") + ". Providers can be seen; adding one, a key and a check need the broker."
	}
	by := map[string]domain.ProviderModule{}
	for _, m := range ms {
		by[m.Name] = m
	}
	return by, ms, ""
}

var providerDone = map[string]string{
	"added":    "Model provider added.",
	"key":      "Key saved, and checked (below). It is not shown; the version counts it. The old value is kept as the previous version in the vault; runs already started keep the value they were given.",
	"checked":  "Checked: the outcome is below.",
	"enabled":  "Switched on: agents can be saved with it again.",
	"disabled": "Switched off: agents can no longer be saved with it. Runs of agent versions that already use it are not stopped.",
	"removed":  "Model provider removed, with its models, its key's rows and its vault entry (every version).",
	"models":   "Models saved.",
	"signedin": "Signed in: Claude answered with the token, and it is saved.",
}

func (s *S) providersPage(w http.ResponseWriter, r *http.Request, u *core.User) {
	s.showProviders(w, r, u, 200, map[string]any{"Done": providerDone[r.URL.Query().Get("done")]})
}

func (s *S) showProviders(w http.ResponseWriter, r *http.Request, u *core.User, status int, data map[string]any) {
	by, ms, modErr := s.modules(r)
	ps, err := s.Providers.List(r.Context())
	if err != nil {
		data["ListError"] = "The providers cannot be listed: the database did not answer."
	}
	var cards []providerVM
	for _, p := range ps {
		agents, _ := s.Providers.AgentsOn(r.Context(), p.Name)
		cards = append(cards, providerOf(p, by, agents))
	}
	var mods []moduleVM
	for _, m := range ms {
		mods = append(mods, moduleOf(m, s.Providers.Refused(r.Context(), m)))
	}
	data["Providers"], data["Modules"], data["ModulesError"] = cards, mods, modErr
	s.show(w, r, u, status, "Model providers", "providers", data)
}

func (s *S) providerNew(w http.ResponseWriter, r *http.Request, u *core.User) {
	if !u.CanDecide() {
		http.Error(w, "Only the owner adds a model provider.", http.StatusForbidden)
		return
	}
	s.showNew(w, r, u, 200, r.URL.Query().Get("module"), map[string]any{"Next": core.LocalPath(r.URL.Query().Get("next"))})
}

// showNew is the add form of one module (the component M6's first run embeds: template provider_add_form, with Next).
func (s *S) showNew(w http.ResponseWriter, r *http.Request, u *core.User, status int, module string, data map[string]any) {
	m, err := s.Providers.Module(r.Context(), module)
	if err != nil {
		data["Refusal"] = err.Error()
		s.showProviders(w, r, u, svc.Code(err), data)
		return
	}
	mv := moduleOf(m, s.Providers.Refused(r.Context(), m))
	if _, ok := data["Form"]; !ok {
		data["Form"] = map[string]string{"auth": string(m.Manifest.DefaultAuth().Kind)}
	}
	var names []string
	for _, o := range m.Manifest.Auth {
		names = append(names, domain.DefaultProviderName(m.Name, m.Manifest, o.Kind))
	}
	data["Module"], data["DefaultNames"], data["SignIns"] = mv, strings.Join(names, " or "), s.SignIns != nil
	s.show(w, r, u, status, "Add "+mv.Title, "provider_new", data)
}

func (s *S) providerAdd(w http.ResponseWriter, r *http.Request, u *core.User) {
	if !s.owner(w, r, u, "add a model provider") {
		return
	}
	if err := parse(w, r, 1); err != nil {
		s.showProviders(w, r, u, 413, map[string]any{"Refusal": err.Error()})
		return
	}
	module, auth, name := r.PostForm.Get("module"), domain.AuthKind(r.PostForm.Get("auth")), strings.TrimSpace(r.PostForm.Get("name"))
	key := strings.TrimSpace(value(r, "key")) // a token pasted with a line end is the token
	next := core.LocalPath(r.PostForm.Get("next"))
	got, err := s.Providers.Add(r.Context(), u.ID, module, auth, name, key)
	if err != nil {
		if got.Provider.ID != 0 { // added; the key did not reach the vault, or the check did not run: the provider's page shows it, with its box
			s.showProvider(w, r, u, svc.Code(err), got.Provider.Name, map[string]any{"Refusal": err.Error()})
			return
		}
		code := svc.Code(err)
		data := map[string]any{"Form": map[string]string{"auth": string(auth), "name": name}, "Next": next}
		if code == 500 {
			data["Refusal"] = "The database did not answer; nothing was added."
		} else {
			data["Refusal"] = err.Error()
		}
		s.showNew(w, r, u, code, module, data)
		return
	}
	if next != "" {
		http.Redirect(w, r, next, http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, providersPath+"/"+url.PathEscape(got.Provider.Name)+"?done=added", http.StatusSeeOther)
}

func (s *S) providerPage(w http.ResponseWriter, r *http.Request, u *core.User) {
	done := r.URL.Query().Get("done")
	data := map[string]any{"Done": providerDone[done]}
	if lead, ok := checkDone[done]; ok {
		data["CheckDone"] = lead
	}
	s.showProvider(w, r, u, 200, r.PathValue("name"), data)
}

// checkDone is the "done" of an action that ended in a Check: the page shows that Check's result as the outcome (and the lead of what was done when it is green), not a green bar over it.
var checkDone = map[string]string{"added": "Model provider added. ", "key": "Key saved. ", "checked": ""}

// providerKeyPage is the page that fixes a refused key: the form that sets or rotates it.
func (s *S) providerKeyPage(w http.ResponseWriter, r *http.Request, u *core.User) {
	if !u.CanDecide() {
		http.Error(w, "Only the owner sets a provider's key.", http.StatusForbidden)
		return
	}
	s.showProviderAs(w, r, u, 200, r.PathValue("name"), "provider_key", map[string]any{})
}

func (s *S) showProvider(w http.ResponseWriter, r *http.Request, u *core.User, status int, name string, data map[string]any) {
	s.showProviderAs(w, r, u, status, name, "provider", data)
}

func (s *S) showProviderAs(w http.ResponseWriter, r *http.Request, u *core.User, status int, name, tpl string, data map[string]any) {
	p, err := s.Providers.Get(r.Context(), name)
	if err != nil {
		if svc.Code(err) == 404 {
			http.NotFound(w, r)
			return
		}
		http.Error(w, "The provider cannot be read: the database did not answer.", http.StatusServiceUnavailable)
		return
	}
	by, _, modErr := s.modules(r)
	agents, _ := s.Providers.AgentsOn(r.Context(), name)
	v := providerOf(p, by, agents)
	if lead, ok := data["CheckDone"].(string); ok && v.Check.Checked { // the Check's result is the outcome of the action that ran it
		bar := v.Check
		bar.ID = "prov-check-bar"
		if bar.OK {
			bar.Text = lead + bar.Text
		}
		data["Bar"], data["Done"] = bar, ""
		v.Check.SaidAbove = !bar.OK // a red banner says it with its fix buttons: the line of the last check only points to it
	}
	v.CanSignIn = v.CanSignIn && s.SignIns != nil
	data["P"], data["ModulesError"] = v, modErr
	if v.OAuth {
		on, err := s.Providers.UnattendedOAuth(r.Context())
		data["Unattended"], data["UnattendedKnown"] = on, err == nil
	}
	s.show(w, r, u, status, name, tpl, data)
}

// refuseProvider re-renders the provider's page with the service's refusal: its words, and for a Remove of a used one each agent with its page.
func (s *S) refuseProvider(w http.ResponseWriter, r *http.Request, u *core.User, name string, err error) {
	data := map[string]any{}
	var cr *domain.CannotRemove
	if errors.As(err, &cr) {
		var uses []useVM
		for _, x := range cannotUses(cr) {
			uses = append(uses, holderWords(x))
		}
		data["InUse"] = uses
	}
	code := svc.Code(err)
	if code == 500 {
		data["Refusal"] = "The database did not answer; nothing was changed."
	} else {
		data["Refusal"] = err.Error()
	}
	s.showProvider(w, r, u, code, name, data)
}

func (s *S) providerKey(w http.ResponseWriter, r *http.Request, u *core.User) {
	name := r.PathValue("name")
	if !s.owner(w, r, u, "set a provider's key") {
		return
	}
	if err := parse(w, r, 1); err != nil {
		s.showProvider(w, r, u, 413, name, map[string]any{"Refusal": err.Error()})
		return
	}
	if _, err := s.Providers.SetKey(r.Context(), u.ID, name, strings.TrimSpace(value(r, "key"))); err != nil {
		s.refuseProvider(w, r, u, name, err)
		return
	}
	http.Redirect(w, r, providersPath+"/"+url.PathEscape(name)+"?done=key", http.StatusSeeOther)
}

func (s *S) providerCheck(w http.ResponseWriter, r *http.Request, u *core.User) {
	name := r.PathValue("name")
	if !s.owner(w, r, u, "check a provider") {
		return
	}
	if _, err := s.Providers.Check(r.Context(), u.ID, name); err != nil {
		s.refuseProvider(w, r, u, name, err)
		return
	}
	http.Redirect(w, r, providersPath+"/"+url.PathEscape(name)+"?done=checked", http.StatusSeeOther)
}

func (s *S) providerEnabled(w http.ResponseWriter, r *http.Request, u *core.User) {
	name := r.PathValue("name")
	if !s.owner(w, r, u, "switch a provider") {
		return
	}
	if err := parse(w, r, 0); err != nil {
		s.showProvider(w, r, u, 400, name, map[string]any{"Refusal": err.Error()})
		return
	}
	on := r.PostForm.Get("on") == "1"
	if err := s.Providers.SetEnabled(r.Context(), u.ID, name, on); err != nil {
		s.refuseProvider(w, r, u, name, err)
		return
	}
	http.Redirect(w, r, providersPath+"/"+url.PathEscape(name)+"?done="+map[bool]string{true: "enabled", false: "disabled"}[on], http.StatusSeeOther)
}

func (s *S) providerRemove(w http.ResponseWriter, r *http.Request, u *core.User) {
	name := r.PathValue("name")
	if !s.owner(w, r, u, "remove a provider") {
		return
	}
	if err := s.Providers.Remove(r.Context(), u.ID, name); err != nil {
		s.refuseProvider(w, r, u, name, err)
		return
	}
	http.Redirect(w, r, providersPath+"?done=removed", http.StatusSeeOther)
}

type modelVM struct {
	Model                 string
	Context, MaxOut, Uses int // 0: not known
	Vision, Enabled       bool
}

type offeredVM struct {
	Model           string
	Context, MaxOut int
	Vision, Have    bool
}

func (s *S) modelsPage(w http.ResponseWriter, r *http.Request, u *core.User) {
	s.showModels(w, r, u, 200, r.PathValue("name"), map[string]any{"Done": providerDone[r.URL.Query().Get("done")]})
}

func (s *S) showModels(w http.ResponseWriter, r *http.Request, u *core.User, status int, name string, data map[string]any) {
	p, err := s.Providers.Get(r.Context(), name)
	if err != nil {
		if svc.Code(err) == 404 {
			http.NotFound(w, r)
			return
		}
		http.Error(w, "The provider cannot be read: the database did not answer.", http.StatusServiceUnavailable)
		return
	}
	var ms []modelVM
	for _, m := range p.Models {
		ms = append(ms, modelVM{m.ID, m.ContextTokens, m.MaxOutputTokens, m.UsedBy, m.Vision, m.Enabled})
	}
	data["Name"], data["Models"], data["ByHand"], data["OAuth"] = name, ms, p.Module == "", p.Auth == domain.AuthAnthropicOAuth
	if data["Offered"] != nil {
		if data["AlsoAdd"], err = s.subscriptions(r.Context(), p); err != nil {
			http.Error(w, "The providers cannot be read: the database did not answer.", http.StatusServiceUnavailable)
			return
		}
	}
	s.show(w, r, u, status, name+" models", "provider_models", data)
}

// subscriptions are the subscription providers a list read on an API-key provider may also be added to: a subscription token cannot read a list itself, and the same module's models are the
// same company's. None for a subscription provider, or one added by hand.
func (s *S) subscriptions(ctx context.Context, p domain.Provider) (out []string, err error) {
	if p.Module == "" || p.Auth == domain.AuthAnthropicOAuth {
		return nil, nil
	}
	all, err := s.Providers.List(ctx)
	for _, x := range all {
		if x.Module == p.Module && x.Auth == domain.AuthAnthropicOAuth {
			out = append(out, x.Name)
		}
	}
	return out, err
}

func (s *S) modelsSave(w http.ResponseWriter, r *http.Request, u *core.User) {
	name := r.PathValue("name")
	if !s.owner(w, r, u, "change a provider's models") {
		return
	}
	if err := parse(w, r, 0); err != nil {
		s.showModels(w, r, u, 400, name, map[string]any{"Refusal": err.Error()})
		return
	}
	f := r.PostForm
	c := svc.ModelChange{Action: f.Get("action"), Model: f.Get("model"), Vision: f.Get("vision") != ""}
	var err error
	if c.ContextTokens, err = tokens(f.Get("context_tokens")); err == nil {
		c.MaxOutputTokens, err = tokens(f.Get("max_output_tokens"))
	}
	if err == nil {
		err = s.Providers.ChangeModel(r.Context(), u.ID, name, c)
	}
	if err != nil {
		code := svc.Code(err)
		msg := err.Error()
		if code == 500 {
			msg = "The database did not answer; nothing was changed."
		}
		s.showModels(w, r, u, code, name, map[string]any{"Refusal": msg})
		return
	}
	http.Redirect(w, r, providersPath+"/"+url.PathEscape(name)+"/models?done=models", http.StatusSeeOther)
}

// tokens reads a limit box: empty is not known (0).
func tokens(t string) (int, error) {
	t = strings.TrimSpace(t)
	if t == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(t)
	if err != nil || n < 1 || n > 10000000 {
		return 0, contract.Refuse(422, "Context tokens and the largest answer are whole numbers from 1 to 10000000, or empty when not known.")
	}
	return n, nil
}

// modelsRead asks the provider's module for its list (for a subscription token: the module's known models, nothing is sent) and shows it to tick.
func (s *S) modelsRead(w http.ResponseWriter, r *http.Request, u *core.User) {
	name := r.PathValue("name")
	if !s.owner(w, r, u, "read a provider's models") {
		return
	}
	a, err := s.Providers.ReadModels(r.Context(), name)
	if err != nil {
		s.showModels(w, r, u, svc.Code(err), name, map[string]any{"Refusal": err.Error()})
		return
	}
	p, _ := s.Providers.Get(r.Context(), name)
	have := map[string]bool{}
	for _, m := range p.Models {
		have[m.ID] = true
	}
	var off []offeredVM
	for _, m := range a.Models {
		off = append(off, offeredVM{m.ID, m.ContextTokens, m.MaxOutputTokens, m.Vision, have[m.ID]})
	}
	s.showModels(w, r, u, 200, name, map[string]any{"Offered": off, "OfferedText": a.Text})
}

// modelsAdd adds the ticked models of the provider's list, with the limits the module gives now (read again: the form carries ids only, so no limit is typed in by the page).
func (s *S) modelsAdd(w http.ResponseWriter, r *http.Request, u *core.User) {
	name := r.PathValue("name")
	if !s.owner(w, r, u, "add a provider's models") {
		return
	}
	if err := parse(w, r, 0); err != nil {
		s.showModels(w, r, u, 400, name, map[string]any{"Refusal": err.Error()})
		return
	}
	ticked := map[string]bool{}
	for _, id := range r.PostForm["model"] {
		ticked[id] = true
	}
	a, err := s.Providers.ReadModels(r.Context(), name)
	var specs []domain.ModelSpec
	if err == nil {
		for _, m := range a.Models {
			if ticked[m.ID] {
				specs = append(specs, m)
			}
		}
		err = s.Providers.AddModels(r.Context(), u.ID, name, specs)
	}
	if err == nil && len(r.PostForm["also"]) > 0 {
		var p domain.Provider
		var allowed []string
		if p, err = s.Providers.Get(r.Context(), name); err == nil {
			allowed, err = s.subscriptions(r.Context(), p)
		}
		for _, to := range r.PostForm["also"] {
			if err == nil && slices.Contains(allowed, to) { // the page offers only these; anything else in the form is ignored
				err = s.Providers.AddModels(r.Context(), u.ID, to, specs)
			}
		}
	}
	if err != nil {
		s.showModels(w, r, u, svc.Code(err), name, map[string]any{"Refusal": err.Error()})
		return
	}
	http.Redirect(w, r, providersPath+"/"+url.PathEscape(name)+"/models?done=models", http.StatusSeeOther)
}
