package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"agent_orchestrator/pkg/seccomp"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/web/core"
)

// admin set-password <login>: reads the password from stdin (one line); never from argv, never printed.
// Creates the actor and the owner user when missing, and the system actor the engine and auth audit rows use.
func adminCmd(ctx context.Context, args []string) int {
	if len(args) == 3 && args[0] == "env-image" {
		return envImageCmd(ctx, args[1], args[2])
	}
	if len(args) == 1 && args[0] == "seccomp-browser" {
		return seccompBrowserCmd()
	}
	if len(args) == 1 && args[0] == "first-run-token" {
		return firstRunTokenCmd(ctx)
	}
	if len(args) >= 1 && args[0] == "scrub" {
		return scrubCmd(ctx, args[1:])
	}
	return setPasswordCmd(ctx, args)
}

// seccompBrowserCmd writes the browser's seccomp profile from podman's default on this box (AO_SECCOMP_BROWSER, default /srv/ao_app/seccomp/browser.json); the deploy runs it.
func seccompBrowserCmd() int {
	out := envOr("AO_SECCOMP_BROWSER", "/srv/ao_app/seccomp/browser.json")
	changed, err := seccomp.WriteBrowserSeccomp(seccomp.DefaultSeccomp, out)
	if err != nil {
		fmt.Fprintln(os.Stderr, "seccomp-browser:", err)
		return 1
	}
	fmt.Printf("seccomp-browser: %s %s\n", out, map[bool]string{true: "written", false: "already current"}[changed])
	return 0
}

// setPasswordCmd is `ao admin set-password <login> [--role ...]`: the password is read from stdin, never from argv, never printed.
func setPasswordCmd(ctx context.Context, args []string) int {
	role := "owner"
	if len(args) == 4 && args[2] == "--role" {
		role = args[3]
		args = args[:2]
	}
	if len(args) != 2 || args[0] != "set-password" || (role != "owner" && role != "admin" && role != "member" && role != "viewer") {
		fmt.Fprintln(os.Stderr, "usage: ao admin set-password <login> [--role owner|admin|member|viewer]   (password on stdin) | ao admin env-image <env> <image> | ao admin seccomp-browser | ao admin first-run-token | ao admin scrub [--db [--project SLUG]] DIR... (values on stdin)")
		return 2
	}
	login := args[1]
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	pw := strings.TrimRight(line, "\r\n")
	if err := core.CheckNewPassword(pw); err != nil {
		fmt.Fprintln(os.Stderr, "set-password:", err)
		return 1
	}
	hash, err := core.HashPassword(pw)
	if err != nil {
		fmt.Fprintln(os.Stderr, "set-password:", err)
		return 1
	}
	db, err := store.Open(ctx, os.Getenv("AO_DSN"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "set-password:", err)
		return 1
	}
	defer db.Close()
	if err := store.SetPassword(ctx, db, login, role, hash); err != nil {
		fmt.Fprintln(os.Stderr, "set-password:", err)
		return 1
	}
	fmt.Printf("password set for %s\n", login)
	return 0
}

// firstRunTokenCmd is `ao admin first-run-token`: makes a one-time first-run token (24 hours) and prints it alone on stdout, for ops/install.sh to put into the one URL it prints.
// Once an owner exists it prints nothing and exits 3: the install then prints the plain sign-in address.
func firstRunTokenCmd(ctx context.Context) int {
	db, err := store.Open(ctx, os.Getenv("AO_DSN"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "first-run-token:", err)
		return 1
	}
	defer db.Close()
	token, err := store.FirstRun{DB: db}.Issue(ctx, store.FirstRunTTL)
	if errors.Is(err, store.ErrOwnerExists) {
		return 3
	} else if err != nil {
		fmt.Fprintln(os.Stderr, "first-run-token:", err)
		return 1
	}
	fmt.Println(token)
	return 0
}
