package main

import (
	"context"
	"fmt"
	"os"
	"sort"

	"agent_orchestrator/pkg/sitehealth"
)

// sitehealthCmd: `ao sitehealth <site url> [page ...]` looks at a site the way a visitor's browser does (GET only; pkg/sitehealth) and exits 1, saying in words what does not answer 200.
// It is the same check the connector runner applies around every verb (pkg/connector/guard.go); ci/gates/outside-effects.sh and ops/slice-end.sh call it.
func sitehealthCmd(ctx context.Context, args []string) int {
	if len(args) < 1 {
		fmt.Fprintln(os.Stderr, "usage: ao sitehealth <site url> [page ...]")
		return 2
	}
	r, err := sitehealth.Check(ctx, nil, args[0], args[1:]...)
	if err != nil {
		fmt.Fprintln(os.Stderr, "sitehealth:", err)
		return 2
	}
	keys := make([]string, 0, len(r))
	for k := range r {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Printf("%3d  %s\n", r[k], k)
	}
	if len(r.Bad()) > 0 {
		fmt.Println("SITE HEALTH RED: " + r.Words())
		return 1
	}
	fmt.Println("SITE HEALTH OK: " + r.Words())
	return 0
}
