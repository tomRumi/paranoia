package main

import (
	"context"
	"flag"
	"fmt"
	"os"
)

// gitCmd: `ao git init SLUG [--from DIR]` makes the bare repository a project keeps its work in (design 9.4): the files of DIR as its first commit. A project without one has a scratch /work and
// works on its target through MCP. Safe to run again. (AO_GIT_DIR, AO_GITSYNC_SCRIPT)
func gitCmd(ctx context.Context, args []string) int {
	if len(args) < 2 || args[0] != "init" {
		fmt.Fprintln(os.Stderr, "usage: ao git init SLUG [--from DIR]   (AO_GIT_DIR, AO_GITSYNC_SCRIPT)")
		return 2
	}
	fs := flag.NewFlagSet("git init", flag.ContinueOnError)
	from := fs.String("from", "", "a directory whose files become the first commit")
	if fs.Parse(args[2:]) != nil {
		return 2
	}
	gs := gitStore()
	if gs == nil {
		fmt.Fprintln(os.Stderr, "git init: AO_GIT_DIR is not set")
		return 1
	}
	if err := gs.Init(ctx, args[1], *from); err != nil {
		fmt.Fprintln(os.Stderr, "git init:", err)
		return 1
	}
	p, _ := gs.Repo(args[1])
	fmt.Println("repository:", p)
	return 0
}
