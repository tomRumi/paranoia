//go:build breakfixture

package launcher

import (
	"encoding/json"
	"os"
)

// rawResult is the read agentfs replaced: it follows a symlink out of the outbox. It exists only in the rail build (ci/broker/breakbroker.sh), to show the test can see the difference.
func rawResult(path string) json.RawMessage {
	if b, err := os.ReadFile(path); err == nil && json.Valid(b) {
		return b
	}
	return nil
}
