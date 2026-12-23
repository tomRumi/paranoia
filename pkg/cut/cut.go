// Package cut bounds a harness's, a program's or an error's text before it is stored in a history row or a reason: what is left out is said to be gone, as no inbox file can have it.
package cut

import "strings"

// Max is how much of such a text is kept: as much as a result's summary (pkg/broker submit_result).
const Max = 4000

// Keep is s, or its first Max bytes (never half a character) with the mark that the rest is gone.
func Keep(s string) string {
	if len(s) <= Max {
		return s
	}
	return strings.ToValidUTF8(s[:Max], "") + "... (cut; the rest is not kept)"
}
