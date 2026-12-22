package main

import (
	"context"
	"flag"
	"fmt"
	"os"

	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/store"
)

// harness install DIR: records a harness tree (design 8.1): its manifest, the hash of its files, its path. `--contract-ok` says ci/harness-contract passed for exactly this tree (the script
// that ran the test passes it, only after the test went green); `--proof FILE` gives a release's harness-trees/PROOFS.json (v3 M3 §4.6): the tree is proven when one proof is for exactly
// its hash, which is how a product install proves the trees its release carries without running any test. A tree without either mark cannot be used by an agent (the engine and readiness
// both refuse it). `--current` makes it the version new runs use when it is proven (an unproven tree never takes the mark from the current version; the first version of a name is
// current without it).
// harness hash DIR: the tree hash `install` records (seed.TreeSHA256), with no database: what the release's gate (ci/gates/harness-proof-matches.sh) and the prover compare.
func harnessCmd(ctx context.Context, args []string) int {
	if len(args) == 2 && args[0] == "hash" {
		sha, err := seed.TreeSHA256(args[1])
		if err != nil {
			fmt.Fprintln(os.Stderr, "harness:", err)
			return 1
		}
		fmt.Println(sha)
		return 0
	}
	if len(args) < 2 || args[0] != "install" {
		fmt.Fprintln(os.Stderr, "usage: ao harness install DIR [--contract-ok] [--proof PROOFS.json] [--current] | ao harness hash DIR")
		return 2
	}
	fs := flag.NewFlagSet("harness install", flag.ContinueOnError)
	ok := fs.Bool("contract-ok", false, "the harness passed the contract test")
	proofFile := fs.String("proof", "", "a release's PROOFS.json: proven when a proof is for exactly this tree")
	cur := fs.Bool("current", false, "make this version the current one")
	dir := args[1]
	if err := fs.Parse(args[2:]); err != nil {
		return 2
	}
	var proofs []seed.Proof
	if *proofFile != "" {
		var err error
		if proofs, err = seed.ReadProofs(*proofFile); err != nil {
			fmt.Fprintln(os.Stderr, "harness:", err)
			return 1
		}
	}
	db, err := store.Open(ctx, os.Getenv("AO_DSN"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "harness:", err)
		return 1
	}
	defer db.Close()
	r, err := seed.InstallHarnessProof(ctx, db, dir, *ok, *cur, proofs)
	if err != nil {
		fmt.Fprintln(os.Stderr, "harness:", err)
		return 1
	}
	kept := ""
	if r.KeptCurrent != "" {
		kept = fmt.Sprintf("; not proven, so not made current: kept %s %s current", r.Name, r.KeptCurrent)
	}
	fmt.Printf("harness: %s %s installed, tree %s, contract_ok=%v%s%s\n", r.Name, r.Version, r.SHA[:12], r.ContractOK, proofWords(r, *proofFile != ""), kept)
	return 0
}

// proofWords: what the proofs said of this tree, for the deploy's log.
func proofWords(r seed.HarnessRecord, given bool) string {
	switch {
	case !given:
		return ""
	case r.Proof != nil:
		return fmt.Sprintf(" (proven by %s of release %s, %s)", r.Proof.Suite, r.Proof.Release, r.Proof.RanAt)
	case r.Mismatch != nil:
		return fmt.Sprintf(" (NOT proven: the release proved %s %s with tree %.12s, this tree is %.12s; agents cannot use it)", r.Name, r.Version, r.Mismatch.TreeSHA256, r.SHA)
	default:
		return " (the release carries no proof of this harness; agents cannot use it until its contract test passes)"
	}
}
