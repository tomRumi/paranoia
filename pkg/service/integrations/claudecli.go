package integrations

// Everything Paranoia knows about the Claude program it signs in with: the two commands, and what is read from their output. It was read from Claude Code 2.1.311; a harness
// release that changes these screens changes this file and its test (signin_test.go holds the texts).

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

const claudeBin = "/opt/harness/claude"

var claudeEnv = []string{"TERM=xterm-256color", "CLAUDE_CODE_MAX_RETRIES=3", "DISABLE_AUTOUPDATER=1", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1"}

// ptyDriver runs `setup-token` in a terminal 1000 columns wide (without a terminal it prints nothing, and in a narrow one the link is broken). It passes the screen on to
// stdout and types each line of stdin, with Enter as a keystroke of its own.
const ptyDriver = `import fcntl, os, pty, select, struct, sys, termios, time
pid, fd = pty.fork()
if pid == 0:
    fcntl.ioctl(0, termios.TIOCSWINSZ, struct.pack("HHHH", 50, 1000, 0, 0))
    os.execv(sys.argv[1], sys.argv[1:])
pending = b""
while True:
    ready = select.select([0, fd], [], [])[0]
    if fd in ready:
        try:
            data = os.read(fd, 4096)
        except OSError:
            break
        if not data:
            break
        os.write(1, data)
    if 0 in ready:
        data = os.read(0, 4096)
        if not data:
            os.kill(pid, 9)
            break
        pending += data
        while b"\n" in pending:
            line, pending = pending.split(b"\n", 1)
            os.write(fd, line)
            time.sleep(0.3)
            os.write(fd, b"\r")
os.waitpid(pid, 0)
`

// The token goes in on stdin: not an argument, not a variable of the container's definition.
const askScript = `IFS= read -r CLAUDE_CODE_OAUTH_TOKEN && export CLAUDE_CODE_OAUTH_TOKEN && exec ` + claudeBin + ` -p "$1" --model "$2" --output-format json </dev/null`

func loginCommand() []string { return []string{"python3", "-c", ptyDriver, claudeBin, "setup-token"} }

func askCommand(model string) []string {
	return []string{"bash", "-c", askScript, "signin", "Say ok", model}
}

var (
	linkRe   = regexp.MustCompile("\x1b\\]8;[^;\x07\x1b]*;(https://claude\\.com/[^\x07\x1b\\s]+)(?:\x07|\x1b\\\\)")
	escapeRe = regexp.MustCompile("\x1b\\][^\x07\x1b]*(?:\x07|\x1b\\\\)|\x1b\\[[0-?]*[ -/]*[@-~]|\x1b.")
	tokenRe  = regexp.MustCompile("(sk-an" + "t-oat01-[A-Za-z0-9_-]{20,})[^A-Za-z0-9_-]")
)

// screen is what one stretch of the sign-in's output says. retry: the program shows an error and waits for Enter; badCode: the error is about the pasted code.
type screen struct {
	link, token    string
	retry, badCode bool
}

func readScreen(out []byte) screen {
	var s screen
	if m := linkRe.FindAllSubmatch(out, -1); m != nil {
		s.link = string(m[len(m)-1][1])
	}
	plain := escapeRe.ReplaceAll(out, []byte(" "))
	if m := tokenRe.FindSubmatch(plain); m != nil { // only once something follows it: a chunk may end inside the token
		s.token = string(m[1])
	}
	words := string(bytes.Join(bytes.Fields(plain), nil)) // the screen places words with cursor moves, so spaces say nothing
	if _, after, ok := strings.Cut(words, "OAutherror:"); ok && strings.Contains(after, "toretry") {
		s.retry = true
		s.badCode = strings.Contains(after, "wasn'taccepted") || strings.HasPrefix(after, "Invalidcode")
	}
	return s
}

// readAnswer judges `claude -p --output-format json` by its exit code and is_error (a refused token also says subtype "success"). why is "" when Claude answered.
func readAnswer(out []byte, exit int) (why string) {
	var a struct {
		Type    string `json:"type"`
		IsError *bool  `json:"is_error"`
		Status  int    `json:"api_error_status"`
		Result  string `json:"result"`
	}
	found := false
	for _, line := range bytes.Split(out, []byte("\n")) {
		if json.Unmarshal(bytes.TrimSpace(line), &a) == nil && a.Type == "result" && a.IsError != nil {
			found = true
			break
		}
	}
	switch {
	case !found:
		return fmt.Sprintf("The Claude program gave no answer (exit %d).", exit)
	case exit == 0 && !*a.IsError:
		return ""
	case a.Status == 401:
		return "Claude refused the token (401)."
	case a.Status == 403:
		return "Claude does not allow this account to use the token (403)."
	case a.Status == 429:
		return "The account is at its usage limit (429), so Claude did not answer. Try again later."
	case a.Status != 0:
		return fmt.Sprintf("Claude answered with an error (%d).", a.Status)
	}
	return "Claude's server could not be reached, so there was no answer."
}
