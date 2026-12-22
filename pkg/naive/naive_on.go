//go:build breakfixture

package naive

import (
	"os"
	"strings"
)

var off = map[string]bool{}

func init() {
	for _, n := range strings.Split(os.Getenv("AO_NAIVE"), ",") {
		if n = strings.TrimSpace(n); n != "" {
			off[n] = true
		}
	}
}

// On reports whether the named guard rail is switched off by AO_NAIVE (a comma list).
func On(name string) bool { return off[name] }
