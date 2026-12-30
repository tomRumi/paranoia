package gate

import (
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"agent_orchestrator/pkg/cut"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/web/core"
	"agent_orchestrator/web/screens/work"
	"agent_orchestrator/web/webtest"
)

// ownerPages serves the screens on the engine's database, signed in as an owner.
func ownerPages(w *checkWorld) func(path string) string {
	t := w.T
	t.Helper()
	hash, _ := core.HashPassword("a long enough password")
	w.X(`WITH a AS (INSERT INTO ao.actors(kind,name) VALUES ('user','pages') RETURNING id) INSERT INTO ao.users(id,login,display_name,role,password_hash) SELECT id,'pages','pages','owner',$1 FROM a`, hash)
	srv := core.New(w.Pool, 1)
	work.Register(work.Deps{Core: srv, DB: w.Pool, Cards: &store.Cards{DB: w.Pool}})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if resp, err := webtest.PostForm(c, ts.URL+"/login", url.Values{"login": {"pages"}, "password": {"a long enough password"}}); err != nil || resp.StatusCode != 303 {
		t.Fatalf("login: %v %v", resp, err)
	}
	return func(path string) string {
		resp, err := c.Get(ts.URL + path)
		if err != nil || resp.StatusCode != 200 {
			t.Fatalf("GET %s: %v %v", path, resp, err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return string(b)
	}
}

// fullReason is a reason as long as one check may hand in.
func fullReason(of string) string {
	s := strings.Repeat("the "+of+" is unclear and ", 200)
	return s[:cut.Max-len(" the end.")] + " the end."
}

// The owner reads why, on the card and in the Inbox, above the button that approves.
func TestTheOwnerReadsWhyChecksEscalated(t *testing.T) {
	const code, security = "Code check (reviewer) escalated: the wording is a business call.", "Security check (architect) escalated: the licence is unclear."
	longCode, longSecurity := fullReason("wording"), fullReason("licence")
	for _, tc := range []struct {
		name, first  string
		codeSays     string
		securitySays string
		want         []string
	}{
		{"one", "approve", "", "the licence is unclear", []string{security}},
		{"two", "escalate", "the wording is a business call", "the licence is unclear", []string{code, security}},
		{"two reasons of full length", "escalate", longCode, longSecurity,
			[]string{"Code check (reviewer) escalated: " + longCode, "Security check (architect) escalated: " + longSecurity}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newCheckWorld(t, Options{})
			w.build()
			if tc.first == "approve" {
				w.pass("k1")
			} else {
				w.end("k1", "escalate", tc.codeSays)
			}
			w.end("k2", "escalate", tc.securitySays)
			w.want("ks", "waiting_gate")
			get := ownerPages(w)
			item := w.Str(`SELECT id::text FROM ao.inbox_items WHERE card_id=$1 AND kind='approval' AND status='open'`, w.card)
			key := w.Str(`SELECT p.prefix||'-'||c.no FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE c.id=$1`, w.card)
			for _, path := range []string{"/inbox/" + item, "/card/" + key} {
				page := get(path)
				from := strings.Index(page, `<section class="pane`)
				if from < 0 {
					t.Fatalf("%s has no request:\n%s", path, page)
				}
				pane := page[from:]
				pane = pane[:strings.Index(pane, "</section>")]
				approve := strings.Index(pane, ">Approve</button>")
				if approve < 0 {
					t.Fatalf("%s has no Approve button:\n%s", path, pane)
				}
				for _, want := range tc.want {
					if i := strings.Index(pane, want); i < 0 || i > approve {
						t.Errorf("%s does not say above Approve: %q\n%s", path, want, pane)
					}
				}
				if tc.first == "approve" && strings.Contains(pane, "Code check (reviewer) escalated") {
					t.Errorf("%s names a check that passed:\n%s", path, pane)
				}
			}
		})
	}
}
