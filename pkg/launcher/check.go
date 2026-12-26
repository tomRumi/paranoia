package launcher

import (
	"strconv"
	"time"
)

// The script makes HOME and TMPDIR as a harness's shell has them and runs the command with no login shell.
const checkScript = `mkdir -p "$HOME" "$TMPDIR"; if [ -x /bin/bash ]; then exec /bin/bash -c "$1"; else exec /bin/sh -c "$1"; fi`

// CheckArgs is the podman call that runs a run_check command in the run's container; timeout ends the command inside it, at most limit after its start.
func CheckArgs(container string, limit time.Duration, command string) []string {
	return []string{"exec", "--workdir", "/work", "-e", "HOME=/state/home", "-e", "TMPDIR=/state/tmp", container,
		"/usr/bin/timeout", "-s", "KILL", strconv.Itoa(max(1, int(limit.Seconds()))), "/bin/sh", "-c", checkScript, "sh", command}
}
