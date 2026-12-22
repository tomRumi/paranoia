package connector

import (
	"encoding/json"
	"regexp"
)

// Four verbs of a module that can be registered as a code host (design v3 M3 §5.1; optional, offered through the manifest's verbs, with host_config):
//
//	host_check   the host answers the bot's token: "ok", the host's "api_version", the bot's login, the token's "scopes" (null: not readable), "problems" in words
//	repo_list    "repos": the repositories the bot may push to, each with its default branch
//	webhook      input "url" (Paranoia's webhook listener), the secret as WEBHOOK_SECRET: the repository's hook to it, made or brought up to date; "ok" false with the
//	             host's words when it refuses (a bot that is no admin of the repository), and the project then stays poll-only
//	repo_create  input "name": the bot makes a private repository of that name with its base branch; "ok", "repo" (owner/name as the host names it), "created", "default_branch",
//	             and "detail" in the host's words when it refuses (the name is taken or invalid, the token may not write); a host that cannot make one does not offer the verb

// HostVerbs are those four: optional in the code profile (a module that is not registered as a host, or one whose host makes no webhook, offers fewer or none).
var HostVerbs = []string{"host_check", "repo_list", "webhook", "repo_create"}

var repoNameRe = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

// validateHostVerb holds the answers of the code host verbs.
func validateHostVerb(verb string, out []byte, bad func(string, ...any) error) error {
	switch verb {
	case "host_check":
		var h struct {
			OK         *bool     `json:"ok"`
			APIVersion *string   `json:"api_version"`
			BotLogin   *string   `json:"bot_login"`
			Scopes     *[]string `json:"scopes"`
			Problems   []string  `json:"problems"`
			Text       *string   `json:"text"`
		}
		if json.Unmarshal(out, &h) != nil || h.OK == nil {
			return bad(`"ok" must be true or false, "scopes" a list of texts or null, "problems" a list of texts`)
		}
		if *h.OK && (h.BotLogin == nil || *h.BotLogin == "") {
			return bad(`an ok host_check names the bot ("bot_login")`)
		}
	case "repo_list":
		var l struct {
			Repos *[]struct {
				Repo          string `json:"repo"`
				Push          *bool  `json:"push"`
				DefaultBranch string `json:"default_branch"`
			} `json:"repos"`
			Text *string `json:"text"`
		}
		if json.Unmarshal(out, &l) != nil || l.Repos == nil {
			return bad(`"repos" must be a list of {repo, push, default_branch}`)
		}
		for i, r := range *l.Repos {
			if !repoNameRe.MatchString(r.Repo) || r.Push == nil {
				return bad(`repository %d: "repo" must be owner/name and "push" true or false`, i)
			}
		}
	case "repo_create":
		var c struct {
			OK     *bool  `json:"ok"`
			Repo   string `json:"repo"`
			Detail string `json:"detail"`
		}
		if json.Unmarshal(out, &c) != nil || c.OK == nil {
			return bad(`"ok" must be true or false, with "repo" (owner/name) when it is made and "detail" in words when it is not`)
		}
		if *c.OK && !repoNameRe.MatchString(c.Repo) {
			return bad(`a repository that was made names itself ("repo": owner/name)`)
		}
		if !*c.OK && c.Detail == "" {
			return bad(`a repository that was not made says why ("detail")`)
		}
	case "webhook":
		var h struct {
			OK      *bool  `json:"ok"`
			Created bool   `json:"created"`
			ID      int64  `json:"id"`
			Detail  string `json:"detail"`
		}
		if json.Unmarshal(out, &h) != nil || h.OK == nil {
			return bad(`"ok" must be true or false, with "detail" in words`)
		}
		if !*h.OK && h.Detail == "" {
			return bad(`a webhook that is not there says why ("detail")`)
		}
	}
	return nil
}
