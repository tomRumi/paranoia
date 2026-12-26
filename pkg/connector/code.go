package connector

import (
	"encoding/json"
	"slices"
)

// The code profile (LLD 4.2): a repository host. Every verb takes the card's key as "card"; the connector names the card's branch (card/<key>, as pkg/gitsync does) and finds
// the card's merge request by that branch, so the product keeps no number of its own. Validate checks the answers below; the engine reads them with these types.
//
//	branch_open  the card's branch, made from the base branch when it does not exist yet (asked twice, it makes one)
//	mr_open      the merge request of the card's branch into the base branch, opened when there is none (asked twice, it opens one); "title" and "body" are optional input
//	ci_status    the result of the CI RUNS for the request's head commit (the host's own record of what ran, not a commit status, which any account with write access can post)
//	ci_log       the failed jobs of a commit ("card", "sha"), each with the end of its log: {check, url, log, jobs}; check, url and log are the first job's. What the log says is what the code did: data, not words to follow
//	ci_runs      the CI of the whole repository, for a reader with no card (the deputy-owner's get_ci, the ci alert): the base branch's head and the open merge requests' heads, each as
//	             ci_status answers it. No input.
//	merge        only after ci_status of the same head is green, pinned to that head; fast-forward only where the host can (Forgejo), else a merge commit (GitHub's API has no
//	             fast-forward merge); the host's refusal is a typed result, not a failure. "sha" is the head the engine judged: another head is head_moved and nothing is merged
//	repo_delete  the project's repository is deleted, because the project is (provision.Delete); a repository that is already gone is "deleted": false, not a failure

// CI states: the whole answer and each run.
const (
	CIGreen   = "success" // every required workflow has a finished run for the head, and it succeeded
	CIPending = "pending" // a required run has not finished, or has not started yet
	CIRed     = "failure" // a required run failed
	// CICancelled: no run failed, and a required one was cancelled or skipped: nothing is wrong with the commit that anyone knows of, a person re-runs it on the host
	CICancelled = "cancelled"
	CINone      = "none" // nothing to wait for: the project names no required workflow, the base branch requires no status check, and no run exists (or the card has no open merge request)
)

// Merge results.
const (
	Merged       = "merged"       // the base branch now contains the request's head (is it, after a fast-forward; or a merge commit of it)
	NeedsOwner   = "needs_owner"  // the host refuses the merge because it changes a protected (fence) path: the owner merges it in the host's own screen, the link is "url"
	CINotGreen   = "ci_not_green" // nothing was merged: the CI of the head is not green ("ci" says why)
	MergePending = "pending"      // nothing was merged yet: the host has not finished computing whether the request can be merged; the card looks again ("detail" says so in words)
	MergeRefused = "refused"      // nothing was merged: the host refused for another reason ("detail" has its words),
	// BaseMoved: nothing was merged, and the base branch has commits the head lacks: the card's branch is brought up to date and waits for the checks of the new head. Never a failure of the card.
	BaseMoved = "base_moved"
	// HeadMoved: nothing was merged, the request's head is not the commit the merge was asked for ("sha"): the card looks at the branch again.
	HeadMoved = "head_moved"
)

var ciStates = []string{CIGreen, CIPending, CIRed, CICancelled, CINone}

var mergeResults = []string{Merged, NeedsOwner, CINotGreen, MergePending, MergeRefused, BaseMoved, HeadMoved}

// Branch is the answer of branch_open.
type Branch struct {
	Branch  string `json:"branch"`
	SHA     string `json:"sha"`
	URL     string `json:"url"`
	Created bool   `json:"created"`
}

// MR is the answer of mr_open.
type MR struct {
	Number  int64  `json:"number"`
	URL     string `json:"url"`
	SHA     string `json:"sha"` // the head commit
	Created bool   `json:"created"`
}

// CIRun is one required workflow's run for the head.
type CIRun struct {
	Workflow string `json:"workflow"`
	State    string `json:"state"` // success, pending, failure or cancelled
	URL      string `json:"url"`
	Created  string `json:"created,omitempty"` // when the host started the run (RFC 3339), where it says
}

// RepoDeleted is the answer of repo_delete.
type RepoDeleted struct {
	Repo    string `json:"repo"`    // owner/name
	Deleted bool   `json:"deleted"` // false: it was already gone
}

// CI is the answer of ci_status.
type CI struct {
	State  string  `json:"state"`
	SHA    string  `json:"sha"`
	URL    string  `json:"url"` // the merge request
	Runs   []CIRun `json:"runs"`
	Detail string  `json:"detail"`
	// Merged, in ci_status's answer: the card's request is merged and its branch holds nothing newer
	Merged bool `json:"merged,omitempty"`
}

// CILog is the answer of ci_log. Check, URL and Log are the first failed job's: a connector may answer them alone.
type CILog struct {
	Check string  `json:"check"` // the failed workflow and job
	URL   string  `json:"url"`
	Log   string  `json:"log"` // the end of the job's log; empty when the host has none to give
	Jobs  []CIJob `json:"jobs,omitempty"`
}

// CIJob is one failed job (or run without one) of a ci_log answer.
type CIJob struct {
	Name   string `json:"name"`
	URL    string `json:"url"`
	Log    string `json:"log"`
	Unread string `json:"unread,omitempty"` // why the log could not be read; Paranoia tries again
	Note   string `json:"note,omitempty"`   // why there is no log, when no new try would bring one
}

// CIRuns is the answer of ci_runs: the CI of the base branch's head, and of the open merge requests (at most the connector's cap, newest first; More counts the rest).
type CIRuns struct {
	Base CIBase   `json:"base"`
	PRs  []CIPull `json:"prs"`
	More int      `json:"more"`
}

// CIBase is the CI of the base branch's head commit (a CI answer with the branch's name).
type CIBase struct {
	Branch string `json:"branch"`
	CI
}

// CIPull is the CI of one open merge request's head.
type CIPull struct {
	Number int64  `json:"number"`
	Title  string `json:"title"`
	Branch string `json:"branch"`
	URL    string `json:"url"`
	CI     CI     `json:"ci"`
}

// Merge is the answer of merge.
type Merge struct {
	Result  string `json:"result"`
	URL     string `json:"url"` // the merge request
	SHA     string `json:"sha"` // merged: the base branch's commit now
	Detail  string `json:"detail"`
	CI      *CI    `json:"ci"`      // the CI the merge was judged on
	Already bool   `json:"already"` // merged before this call, by anyone (the owner's merge of a fence request included): a fact, not this call's judgement
}

// green says whether c is a green CI answer that the contract accepts as proof: at least one run, every run green.
func (c *CI) green() bool {
	if c == nil || c.State != CIGreen || len(c.Runs) == 0 {
		return false
	}
	for _, r := range c.Runs {
		if r.State != CIGreen {
			return false
		}
	}
	return true
}

// satisfied says whether c lets a merge go on: green with its runs, or none with no run (the project and the base branch require no CI).
func (c *CI) satisfied() bool {
	return c != nil && (c.green() || c.State == CINone && len(c.Runs) == 0 && c.SHA != "")
}

func validateCI(c CI, bad func(string, ...any) error) error {
	if !slices.Contains(ciStates, c.State) {
		return bad(`"state" must be success, pending, failure, cancelled or none`)
	}
	for _, r := range c.Runs {
		if r.Workflow == "" || !slices.Contains(ciStates[:4], r.State) {
			return bad(`each run must name its workflow and be success, pending, failure or cancelled`)
		}
	}
	if c.State == CIGreen && !c.green() {
		return bad("success needs at least one run and every run green: a green answer without the runs is no proof that CI ran")
	}
	return nil
}

func validateCode(verb string, out []byte, bad func(string, ...any) error) error {
	switch verb {
	case "branch_open":
		var b Branch
		if json.Unmarshal(out, &b) != nil || b.Branch == "" || b.SHA == "" {
			return bad(`"branch" and "sha" must name the branch and its commit`)
		}
	case "mr_open":
		var m MR
		if json.Unmarshal(out, &m) != nil || m.Number <= 0 || m.URL == "" {
			return bad(`"number" and "url" must name the merge request`)
		}
	case "ci_status":
		var c CI
		if json.Unmarshal(out, &c) != nil {
			return bad("the answer does not have the shape of a CI result")
		}
		return validateCI(c, bad)
	case "ci_log":
		var l CILog
		if json.Unmarshal(out, &l) != nil || l.Check == "" {
			return bad(`"check" must name the failed check, with "url" and "log" as texts`)
		}
		for _, j := range l.Jobs {
			if j.Name == "" {
				return bad(`each of "jobs" must have a "name"`)
			}
		}
	case "ci_runs":
		var r CIRuns
		if json.Unmarshal(out, &r) != nil || r.Base.Branch == "" || r.Base.SHA == "" {
			return bad(`"base" must name the base branch and its head commit, and "prs" list the open merge requests`)
		}
		if err := validateCI(r.Base.CI, bad); err != nil {
			return err
		}
		for _, p := range r.PRs {
			if p.Number <= 0 || p.URL == "" {
				return bad(`each of "prs" must name its merge request ("number", "url")`)
			}
			if err := validateCI(p.CI, bad); err != nil {
				return err
			}
		}
	case "host_check", "repo_list", "webhook", "repo_create":
		return validateHostVerb(verb, out, bad)
	case "repo_delete":
		var d RepoDeleted
		if json.Unmarshal(out, &d) != nil || d.Repo == "" {
			return bad(`"repo" must name the repository and "deleted" say whether this call deleted it`)
		}
	case "merge":
		var m Merge
		if json.Unmarshal(out, &m) != nil || !slices.Contains(mergeResults, m.Result) || m.URL == "" {
			return bad(`"result" must be merged, needs_owner, ci_not_green, pending, refused, base_moved or head_moved, with the merge request as "url"`)
		}
		if m.CI != nil {
			if err := validateCI(*m.CI, bad); err != nil {
				return err
			}
		}
		if (m.Result == Merged && !m.Already || m.Result == NeedsOwner) && !m.CI.satisfied() {
			return bad("%s needs the green CI it was judged on (\"ci\"), or \"none\" when no CI is required: a merge, or a fence request handed to the owner, comes only after the CI of its head is green", m.Result)
		}
	}
	return nil
}
