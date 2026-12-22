package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"agent_orchestrator/pkg/connector"
	"agent_orchestrator/pkg/deputy"
)

// get_ci reads the CI of record, the code host's Actions runs, through each project's connector (ops.CICode: the same lister and reader as the ci alert). Named by slug it answers for
// that project; with no slug, for every project whose connector offers CI (not archived ones). A project that cannot be read is said in words inside the answer, not an error of the tool.
type (
	ciRun struct {
		Workflow string `json:"workflow"`
		State    string `json:"state"`
		URL      string `json:"url,omitempty"`
	}
	ciHead struct {
		Branch string  `json:"branch,omitempty"`
		SHA    string  `json:"sha"`
		State  string  `json:"state"`
		Runs   []ciRun `json:"runs"`
	}
	ciPull struct {
		Number int64  `json:"number"`
		Title  string `json:"title"`
		URL    string `json:"url"`
		ciHead
	}
	ciProject struct {
		Project string   `json:"project"`
		Error   string   `json:"error,omitempty"`
		Base    *ciHead  `json:"base,omitempty"`
		OpenPRs []ciPull `json:"open_prs,omitempty"`
		More    int      `json:"more_open_prs,omitempty"`
	}
)

func headOf(branch string, c connector.CI) ciHead {
	h := ciHead{Branch: branch, SHA: c.SHA, State: c.State, Runs: []ciRun{}}
	for _, r := range c.Runs {
		h.Runs = append(h.Runs, ciRun{r.Workflow, r.State, r.URL})
	}
	return h
}

func (s *Server) getCI(ctx context.Context, _ deputy.Caller, args json.RawMessage) (string, error) {
	var in struct{ Project string }
	if err := decode(args, &in); err != nil {
		return "", err
	}
	if s.CI == nil {
		return "", fmt.Errorf("this app has no way to ask a project's code host")
	}
	slugs := []string{strings.TrimSpace(in.Project)}
	if slugs[0] == "" {
		var err error
		if slugs, err = s.CI.Projects(ctx); err != nil {
			return "", fmt.Errorf("the projects with a code host cannot be listed: %v", err)
		}
		if len(slugs) == 0 {
			return "", fmt.Errorf("no project has a code host whose connector offers CI")
		}
	}
	out := []ciProject{}
	for _, slug := range slugs {
		p := ciProject{Project: slug}
		r, err := s.CI.Read(ctx, slug, true)
		switch {
		case errors.Is(err, connector.ErrNoCIRuns):
			p.Error = "its connector has no CI to read"
		case err != nil:
			p.Error = "the CI cannot be read: " + err.Error()
		default:
			b := headOf(r.Base.Branch, r.Base.CI)
			p.Base, p.More = &b, r.More
			for _, x := range r.PRs {
				p.OpenPRs = append(p.OpenPRs, ciPull{Number: x.Number, Title: x.Title, URL: x.URL, ciHead: headOf(x.Branch, x.CI)})
			}
		}
		out = append(out, p)
	}
	return asJSON(map[string]any{"projects": out})
}
