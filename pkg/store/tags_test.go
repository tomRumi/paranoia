package store_test

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"testing"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"

	"github.com/jackc/pgx/v5/pgxpool"
)

func tagWorld(t *testing.T) (context.Context, *pgxpool.Pool, *store.Cards, contract.ActorID) {
	t.Helper()
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	var actor, wf int64
	pool.QueryRow(ctx, `INSERT INTO ao.actors(kind,name) VALUES ('user','owner-t') RETURNING id`).Scan(&actor)
	pool.QueryRow(ctx, `INSERT INTO ao.workflows(slug,name,kind) VALUES ('w','w','template') RETURNING id`).Scan(&wf)
	dbtest.Project(t, ctx, pool, "w", `INSERT INTO ao.projects(slug,prefix,kind,workflow_id) VALUES ('p','P','x',$1) RETURNING id`, wf)
	dbtest.Project(t, ctx, pool, "w", `INSERT INTO ao.projects(slug,prefix,kind,workflow_id) VALUES ('q','Q','x',$1) RETURNING id`, wf)
	return ctx, pool, &store.Cards{DB: pool, Files: t.TempDir(), MaxFile: 1 << 20}, contract.ActorID(actor)
}

func one(ctx context.Context, pool *pgxpool.Pool, sql string, a ...any) (s string) {
	if err := pool.QueryRow(ctx, `SELECT coalesce((`+sql+`)::text,'')`, a...).Scan(&s); err != nil {
		return err.Error()
	}
	return s
}

func onCard(ctx context.Context, pool *pgxpool.Pool, key string) string {
	return one(ctx, pool, `SELECT string_agg(t.name, ',' ORDER BY lower(t.name)) FROM ao.card_tags ct JOIN ao.tags t ON t.id=ct.tag_id JOIN ao.cards c ON c.id=ct.card_id JOIN ao.projects p ON p.id=c.project_id WHERE p.prefix||'-'||c.no=$1`, key)
}

func TestCleanTags(t *testing.T) {
	got, err := store.CleanTags([]string{"  Web\n\tshop ", "ui​", "UI", "", " \x00 "})
	if err != nil || strings.Join(got, "|") != "ui|Web shop" {
		t.Fatalf("%q %v", got, err)
	}
	for _, bad := range []string{strings.Repeat("é", store.MaxTag+1), "a,b"} {
		if _, err := store.CleanTags([]string{bad}); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
	if _, err := store.CleanTags([]string{strings.Repeat("é", store.MaxTag)}); err != nil {
		t.Errorf("%d characters refused: %v", store.MaxTag, err)
	}
}

func TestTagsOnCards(t *testing.T) {
	ctx, pool, cards, by := tagWorld(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	mk := func(project string, tags ...string) string {
		t.Helper()
		key, err := cards.CreateCard(ctx, store.NewCard{Project: project, Title: "t", Tags: tags, By: by, List: "later"})
		must(err)
		return key
	}
	history := func(action string) string {
		return one(ctx, pool, `SELECT string_agg(summary, ' / ' ORDER BY id) FROM ao.history WHERE action=$1 AND actor_id=$2`, action, int64(by))
	}
	a := mk("p", "UI", "Blog")
	if got := onCard(ctx, pool, a); got != "Blog,UI" {
		t.Fatalf("made with tags: %q", got)
	}
	b := mk("p", "ui") // a second spelling is the name the project has
	if got := onCard(ctx, pool, b); got != "UI" {
		t.Fatalf("second spelling: %q", got)
	}
	must(cards.ChangeTags(ctx, b, "Text", 0, by))
	ui := one(ctx, pool, `SELECT t.id FROM ao.tags t JOIN ao.projects p ON p.id=t.project_id WHERE p.slug='p' AND t.name='UI'`)
	must(cards.ChangeTags(ctx, b, "", atoi(ui), by))
	if got := onCard(ctx, pool, b); got != "Text" {
		t.Fatalf("add one, remove one: %q", got)
	}
	title := "new title"
	must(cards.EditBacklog(ctx, b, &title, nil, nil, by))
	if got := onCard(ctx, pool, b); got != "Text" {
		t.Fatalf("an edit without tags changed them: %q", got)
	}
	must(cards.EditBacklog(ctx, b, nil, nil, &[]string{"DB", "UI"}, by))
	if got := onCard(ctx, pool, b); got != "DB,UI" {
		t.Fatalf("replace: %q", got)
	}
	must(cards.EditBacklog(ctx, b, nil, nil, &[]string{}, by))
	if got := onCard(ctx, pool, b); got != "" {
		t.Fatalf("an empty list clears: %q", got)
	}
	if h := history("card.tags_edited"); !strings.HasSuffix(h, "added the tag Text / removed the tag UI / added the tags DB, UI; removed the tag Text / removed the tags DB, UI") {
		t.Fatalf("history: %s", h)
	}

	// a tag of one project cannot be put on a card of another, by any writer
	other := mk("q", "Elsewhere")
	if _, err := pool.Exec(ctx, `INSERT INTO ao.card_tags(card_id,tag_id,project_id) SELECT c.id,t.id,c.project_id FROM ao.cards c, ao.tags t, ao.projects p WHERE p.id=c.project_id AND p.slug='p' AND t.name='Elsewhere'`); err == nil {
		t.Fatal("a card of p took a tag of q")
	}
	if got := onCard(ctx, pool, other); got != "Elsewhere" {
		t.Fatalf("the other project: %q", got)
	}

	pid := atoi(one(ctx, pool, `SELECT id FROM ao.projects WHERE slug='p'`))
	blog := atoi(one(ctx, pool, `SELECT id FROM ao.tags WHERE project_id=$1 AND name='Blog'`, pid))
	if err := cards.RenameTag(ctx, pid, blog, "ui", by); err == nil || !strings.Contains(err.Error(), "already has a tag") {
		t.Fatalf("rename onto another name: %v", err)
	}
	must(cards.RenameTag(ctx, pid, blog, "BLOG", by))
	if got := onCard(ctx, pool, a); got != "BLOG,UI" {
		t.Fatalf("letter case only: %q", got)
	}
	qid := atoi(one(ctx, pool, `SELECT id FROM ao.projects WHERE slug='q'`))
	if err := cards.DeleteTag(ctx, qid, blog, by); err == nil {
		t.Fatal("deleted a tag through another project")
	}
	must(cards.DeleteTag(ctx, pid, blog, by))
	if got := onCard(ctx, pool, a); got != "UI" {
		t.Fatalf("after delete: %q", got)
	}
	if h := history("project.tag_deleted"); h != "deleted the tag BLOG from "+a {
		t.Fatalf("history: %s", h)
	}
}

func TestTwoWritersMakingTheSameNewTag(t *testing.T) {
	ctx, pool, cards, by := tagWorld(t)
	for round := range 10 {
		var keys []string
		for range 2 {
			key, err := cards.CreateCard(ctx, store.NewCard{Project: "p", Title: "t", By: by, List: "later"})
			if err != nil {
				t.Fatal(err)
			}
			keys = append(keys, key)
		}
		name := "n" + strings.Repeat("x", round)
		var wg sync.WaitGroup
		errs := make([]error, 2)
		for i := range 2 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				errs[i] = cards.ChangeTags(ctx, keys[i], name, 0, by)
			}()
		}
		wg.Wait()
		if errs[0] != nil || errs[1] != nil {
			t.Fatal(errs)
		}
		if n := one(ctx, pool, `SELECT count(*) FROM ao.card_tags ct JOIN ao.tags t ON t.id=ct.tag_id WHERE t.name=$1`, name); n != "2" {
			t.Fatalf("round %d: %s cards carry the name", round, n)
		}
	}
}

func atoi(s string) int64 {
	n, _ := strconv.ParseInt(s, 10, 64)
	return n
}
