package main

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"strings"

	"agent_orchestrator/pkg/redact"
	"agent_orchestrator/pkg/store"
)

// admin scrub [--db [--project SLUG]] DIR...: takes the secret values listed on stdin (one per line; never on argv) out of every regular file under each directory (or the file itself), in place, and says how many files
// and values it removed. Nothing is deleted; a link is never followed; the file keeps its owner and mode. With --db the log lines of the runs (of one project with --project) are cleaned
// the same way. It prints counts and paths, never a value. This is the one-off clean-up after finding 2 of the slice-3 review (stored transcripts held the provider key and the Max token)
// and it works for any later leak: the values are the current ones from the vault (ci/box/scrub-secrets.sh reads them, read only, and pipes them in).
func scrubCmd(ctx context.Context, args []string) int {
	var db bool
	var project string
	var dirs []string
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--db":
			db = true
		case "--project":
			if i+1 >= len(args) {
				fmt.Fprintln(os.Stderr, "scrub: --project needs a slug")
				return 2
			}
			i++
			project = args[i]
		default:
			dirs = append(dirs, args[i])
		}
	}
	if len(dirs) == 0 && !db {
		fmt.Fprintln(os.Stderr, "usage: ao admin scrub [--db [--project SLUG]] DIR|FILE...   (secret values on stdin, one per line)")
		return 2
	}
	var vals []string
	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		if v := strings.TrimRight(sc.Text(), "\r"); len(v) >= redact.MinLen {
			vals = append(vals, v)
		}
	}
	set := redact.New(vals...)
	if set.Empty() {
		fmt.Fprintf(os.Stderr, "scrub: no value of %d or more characters on stdin\n", redact.MinLen)
		return 2
	}
	fmt.Printf("scrub: %d value(s) read (not shown)\n", len(vals))
	rc, totalFiles, totalHits := 0, 0, 0
	for _, d := range dirs {
		fi, err := os.Lstat(d)
		if err != nil || !(fi.IsDir() || fi.Mode().IsRegular()) { // a link is never followed: the name of one is refused
			fmt.Printf("scrub: %s is neither a directory nor a regular file\n", d)
			rc = 1
			continue
		}
		var files, hits int
		if fi.IsDir() {
			files, hits, err = set.Tree(d)
		} else if hits, err = set.File(d); hits > 0 {
			files = 1
		}
		totalFiles, totalHits = totalFiles+files, totalHits+hits
		fmt.Printf("scrub: %s files changed %d, values removed %d\n", d, files, hits)
		if err != nil {
			fmt.Printf("scrub: %s stopped: %v\n", d, err)
			rc = 1
		}
	}
	if db {
		n, err := scrubLogLines(ctx, vals, project)
		fmt.Printf("scrub: database log lines changed %d\n", n)
		totalHits += n
		if err != nil {
			fmt.Printf("scrub: database: %v\n", err)
			rc = 1
		}
	}
	fmt.Printf("scrub: total files changed %d, values removed %d\n", totalFiles, totalHits)
	return rc
}

// scrubLogLines replaces each value in the text of log lines and in the commands and output of run_check (a value is a bind parameter, never part of the statement text).
func scrubLogLines(ctx context.Context, vals []string, project string) (int, error) {
	pool, err := store.Open(ctx, os.Getenv("AO_DSN"))
	if err != nil {
		return 0, err
	}
	defer pool.Close()
	n := 0
	for _, v := range vals {
		tag, err := pool.Exec(ctx, `UPDATE ao.log_lines SET text = replace(text, $1::text, $3::text)
			WHERE strpos(text, $1::text) > 0 AND ($2::text = '' OR run_id IN (SELECT r.id FROM ao.runs r JOIN ao.projects p ON p.id=r.project_id WHERE p.slug=$2::text))`, v, project, redact.Mask)
		if err != nil {
			return n, err
		}
		n += int(tag.RowsAffected())
		tag, err = pool.Exec(ctx, `UPDATE ao.run_checks SET command = replace(command, $1::text, $3::text), output = replace(output, $1::text, $3::text), why = replace(why, $1::text, $3::text)
			WHERE (strpos(command, $1::text) > 0 OR strpos(output, $1::text) > 0 OR strpos(why, $1::text) > 0)
			AND ($2::text = '' OR run_id IN (SELECT r.id FROM ao.runs r JOIN ao.projects p ON p.id=r.project_id WHERE p.slug=$2::text))`, v, project, redact.Mask)
		if err != nil {
			return n, err
		}
		n += int(tag.RowsAffected())
	}
	return n, nil
}
