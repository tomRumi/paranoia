// Command jqcopy DEST copies /jq to DEST. It is the entrypoint of the jq image in the card's job (.forgejo/workflows/smoke.yml): that image holds /jq and no shell that could copy it.
package main

import (
	"fmt"
	"os"
)

func main() {
	if err := copyProgram("/jq", os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "jqcopy:", err)
		os.Exit(1)
	}
}

func copyProgram(from string, args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("usage: jqcopy DEST")
	}
	b, err := os.ReadFile(from)
	if err != nil {
		return err
	}
	return os.WriteFile(args[0], b, 0o755)
}
