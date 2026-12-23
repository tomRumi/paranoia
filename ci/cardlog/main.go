// cardlog LOGFILE puts the end of a red job's log on the branch's merge request, as a comment whose first line the Forgejo connector reads (verb ci_log): Forgejo gives no job log
// over its API. It reads FJ_URL, REPO, BRANCH, SHA, JOB and TOKEN (the job's own token) from the environment. Exit 1 when the comment could not be posted.
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

const (
	logLines, logBytes = 200, 10000
	tries, pause       = 20, 15 * time.Second // Paranoia opens the request after it pushed the branch: it may not be there yet
)

func main() {
	if len(os.Args) != 2 {
		fmt.Println("usage: cardlog LOGFILE")
		os.Exit(2)
	}
	n, err := post(os.Args[1], os.Getenv, tries, pause)
	if err != nil {
		fmt.Println("cardlog:", err)
		os.Exit(1)
	}
	fmt.Println("cardlog: posted on request", n)
}

func comment(sha, job string, log []byte) string {
	lines := strings.Split(strings.TrimRight(string(log), " \r\n\t"), "\n")
	if len(lines) > logLines {
		lines = lines[len(lines)-logLines:]
	}
	tail := strings.Join(lines, "\n")
	if len(tail) > logBytes {
		tail = tail[len(tail)-logBytes:]
	}
	// fenced: a log mentions nobody and links nowhere
	return fmt.Sprintf("<!-- ci-log sha=%s job=%s -->\n~~~~~~~~\n%s\n~~~~~~~~\n", sha, job, strings.ToValidUTF8(tail, ""))
}

func post(file string, env func(string) string, tries int, pause time.Duration) (int, error) {
	log, err := os.ReadFile(file)
	if err != nil {
		return 0, err
	}
	call := func(method, path string, in, out any) error {
		var body io.Reader
		if in != nil {
			b, err := json.Marshal(in)
			if err != nil {
				return err
			}
			body = bytes.NewReader(b)
		}
		req, err := http.NewRequest(method, strings.TrimRight(env("FJ_URL"), "/")+"/api/v1/repos/"+env("REPO")+path, body)
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "token "+env("TOKEN"))
		req.Header.Set("Content-Type", "application/json")
		res, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
		if err != nil {
			return err
		}
		defer res.Body.Close()
		if res.StatusCode >= 300 {
			return fmt.Errorf("the code host answered %d to %s %s", res.StatusCode, method, path)
		}
		return json.NewDecoder(res.Body).Decode(out)
	}
	for i := range tries {
		if i > 0 {
			time.Sleep(pause)
		}
		for page := 1; page <= 10; page++ {
			var got []struct {
				Number int `json:"number"`
				Head   struct {
					Ref string `json:"ref"`
				} `json:"head"`
			}
			if err := call("GET", fmt.Sprintf("/pulls?state=open&limit=50&page=%d", page), nil, &got); err != nil {
				return 0, err
			}
			for _, p := range got {
				if p.Head.Ref == env("BRANCH") {
					var made struct{}
					return p.Number, call("POST", fmt.Sprintf("/issues/%d/comments", p.Number), map[string]string{"body": comment(env("SHA"), env("JOB"), log)}, &made)
				}
			}
			if len(got) == 0 {
				break
			}
		}
	}
	return 0, fmt.Errorf("no open merge request for %s", env("BRANCH"))
}
