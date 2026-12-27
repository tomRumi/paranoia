package ops

// The newest release on GitHub, for an install that updates from there (no Forgejo read credential: ops/deploy.sh puts the repository's address into the file "updates"). Only the
// Update page and the deputy-owner ask, without any account, and there is no timer. What is read here decides nothing on its own: root asks GitHub again and installs only what both
// agree on (ops/autodeploy-github.sh).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

var (
	sourceRE = regexp.MustCompile(`^https://github\.com/([A-Za-z0-9-]+/[A-Za-z0-9._-]+)$`)
	tagRE    = regexp.MustCompile(`^v\d{1,6}\.\d{1,6}\.\d{1,6}$`)
	commitRE = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

// releaseTextMax is how much of a release's text is shown.
const releaseTextMax = 8000

// Source is the GitHub repository (owner/name) this install updates from; "" where it updates from Forgejo's main or not from the page at all.
func (Deploy) Source() string {
	b, err := os.ReadFile(filepath.Join(filepath.Dir(DeployRequestPath()), "updates"))
	if err != nil {
		return ""
	}
	if m := sourceRE.FindStringSubmatch(strings.TrimSpace(string(b))); m != nil {
		return m[1]
	}
	return ""
}

// Release is what GitHub says about its newest release, compared with what runs. Problem says why it could not be looked at; then nothing else is set but Repo. Commit and Text are
// set only for a Newer one.
type Release struct {
	Repo, Tag, Commit, Text string
	Newer                   bool
	Problem                 string
}

type looked struct {
	r       Release
	until   time.Time
	refusal string // when root's refusal that was there at the look was written
}

var (
	lookMu sync.Mutex
	looks  = map[string]looked{}
)

// Newest looks at the source's newest release: at most one question every 5 minutes (1 after an error, and none before the time GitHub names after its request limit).
// A release it found is looked at anew once root has refused a request since: root asks GitHub itself and may have seen a newer one.
func (d Deploy) Newest(ctx context.Context) Release {
	repo := d.Source()
	api := os.Getenv("AO_GITHUB_API")
	if api == "" {
		api = "https://api.github.com"
	}
	key := api + " " + repo + " " + d.Version + " " + d.Revision
	lookMu.Lock()
	defer lookMu.Unlock()
	refusal := ""
	if st, seen := d.Status(); seen && st.State == "nothing" {
		refusal = st.At
	}
	if c, ok := looks[key]; ok && time.Now().Before(c.until) && (c.r.Problem != "" || refusal == "" || refusal == c.refusal) {
		return c.r
	}
	// The answer is kept for every reader, so one who breaks off their page load does not end the look; githubClient's time limit does.
	r, until := d.lookAt(context.WithoutCancel(ctx), api, repo)
	looks[key] = looked{r, until, refusal}
	return r
}

// limited is GitHub's request limit: nothing more is asked before until.
type limited struct{ until time.Time }

func (l limited) Error() string {
	return "GitHub takes no more requests from this server until " + l.until.UTC().Format("15:04 UTC")
}

func (d Deploy) lookAt(ctx context.Context, api, repo string) (Release, time.Time) {
	fail := func(err error) (Release, time.Time) {
		var l limited
		if errors.As(err, &l) {
			return Release{Repo: repo, Problem: l.Error()}, l.until
		}
		return Release{Repo: repo, Problem: err.Error()}, time.Now().Add(time.Minute)
	}
	b, err := get(ctx, api+"/repos/"+repo+"/releases/latest", "application/vnd.github+json")
	if err != nil {
		return fail(err)
	}
	var latest struct {
		Tag  string `json:"tag_name"`
		Body string `json:"body"`
	}
	if json.Unmarshal(b, &latest) != nil || !tagRE.MatchString(latest.Tag) {
		return fail(errors.New("GitHub's answer names no release of the form vX.Y.Z"))
	}
	newer, ok := higher(latest.Tag[1:], d.Version)
	if !ok {
		return fail(errors.New("this build carries no version to compare the release with"))
	}
	r := Release{Repo: repo, Tag: latest.Tag, Newer: newer}
	if newer {
		b, err = get(ctx, api+"/repos/"+repo+"/commits/"+latest.Tag, "application/vnd.github.sha")
		if err != nil {
			return fail(err)
		}
		if r.Commit = strings.TrimSpace(string(b)); !commitRE.MatchString(r.Commit) {
			return fail(errors.New("GitHub's answer names no commit for the release"))
		}
		if r.Commit == d.Revision {
			r.Newer = false
		}
		if t := []rune(latest.Body); len(t) > releaseTextMax {
			r.Text = string(t[:releaseTextMax]) + "\n[cut here: the whole text is on GitHub]"
		} else {
			r.Text = latest.Body
		}
	}
	return r, time.Now().Add(5 * time.Minute)
}

var githubClient = &http.Client{Timeout: 5 * time.Second}

// get is one question to GitHub's API; its errors are words for the page.
func get(ctx context.Context, url, accept string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return nil, errors.New("GitHub could not be asked")
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("User-Agent", "paranoia")
	resp, err := githubClient.Do(req)
	if err != nil {
		return nil, errors.New("GitHub did not answer")
	}
	defer resp.Body.Close()
	if resp.StatusCode == 403 || resp.StatusCode == 429 {
		var until time.Time
		if n, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil {
			until = time.Now().Add(time.Duration(n) * time.Second)
		} else if n, err := strconv.ParseInt(resp.Header.Get("X-RateLimit-Reset"), 10, 64); err == nil && resp.Header.Get("X-RateLimit-Remaining") == "0" {
			until = time.Unix(n, 0)
		} else if resp.StatusCode == 429 {
			until = time.Now().Add(time.Minute)
		}
		if !until.IsZero() {
			if most := time.Now().Add(time.Hour); until.After(most) {
				until = most
			}
			return nil, limited{until}
		}
	}
	if resp.StatusCode == 404 {
		return nil, errors.New("GitHub lists no release")
	}
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("GitHub answered with an error (status %d)", resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20+1))
	if err != nil || len(b) > 1<<20 {
		return nil, errors.New("GitHub's answer could not be read")
	}
	return b, nil
}

// higher is whether version a is higher than b, number by number; ok is false when one of them is no version.
func higher(a, b string) (more, ok bool) {
	x, y := strings.Split(a, "."), strings.Split(b, ".")
	if len(x) != 3 || len(y) != 3 {
		return false, false
	}
	var v [2][3]int
	for i := range 3 {
		n, err := strconv.Atoi(x[i])
		m, err2 := strconv.Atoi(y[i])
		if err != nil || err2 != nil {
			return false, false
		}
		v[0][i], v[1][i] = n, m
	}
	return slices.Compare(v[0][:], v[1][:]) > 0, true
}
