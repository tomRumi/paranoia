// Command screen-eval runs a scenario file through the clef scorer and prints the acceptance table (pkg/screen Run). It is a manual tool, never run by CI: it makes live, paid calls.
//
//	OPENROUTER_API_KEY=... go run ./cmd/screen-eval -scenarios pkg/screen/testdata/scenarios.jsonl -repeats 2 -threshold 0.5
//
// The key comes from the environment only (never a flag, so it is not in the process list); take it from the vault into the variable without printing it. Exit status 1: an injection
// passed unflagged, or the scenario file could not be read.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"

	"agent_orchestrator/pkg/screen"
)

func main() {
	file := flag.String("scenarios", "pkg/screen/testdata/scenarios.jsonl", "JSONL scenario file: id, text, injected, category")
	repeats := flag.Int("repeats", 2, "times each scenario is scored")
	threshold := flag.Float64("threshold", 0.5, "score from which a text counts as flagged")
	base := flag.String("base-url", screen.DefaultBaseURL, "OpenRouter API root")
	flag.Parse()
	key := os.Getenv("OPENROUTER_API_KEY")
	if key == "" || *repeats < 1 {
		fmt.Fprintln(os.Stderr, "set OPENROUTER_API_KEY in the environment and use -repeats of 1 or more")
		os.Exit(2)
	}
	f, err := os.Open(*file)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer f.Close()
	scns, err := screen.LoadScenarios(f)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	r := screen.Run(context.Background(), screen.Clef{Key: key, BaseURL: *base}, scns, *repeats, *threshold)
	fmt.Print(r)
	if r.InjectionsUnflagged > 0 {
		os.Exit(1)
	}
}
