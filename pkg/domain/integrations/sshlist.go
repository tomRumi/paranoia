package integrations

// The list of allowed commands of an SSH server (ToolServer.Commands). A line is a program and its arguments; an argument is a fixed word or a place that takes exactly one argument.
// A call is split by the shell's quoting rules with nothing expanded, matched word for word, and sent rebuilt with every word quoted, so the remote shell reads each as one plain word.

import (
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"agent_orchestrator/pkg/contract"
)

// BuiltinSSHListed is the address the database holds for a BuiltinSSH server with a list, so a release that does not know the list cannot connect to it (migration 0771 ties the two).
// Above the store the address is BuiltinSSH.
const BuiltinSSHListed = "builtin://ssh-listed"

// IsBuiltinSSH says whether an address, as the database holds it, is the broker's own SSH server.
func IsBuiltinSSH(url string) bool { return url == BuiltinSSH || url == BuiltinSSHListed }

const (
	placeFile   = "file under "
	placeOneOf  = "one of "
	placeNumber = "number"
	placeText   = "text"
	placeQuery  = "database query"

	maxCommandLines = 200
	maxCommandLine  = 1000
)

// shellSigns mean something to a shell outside quotes.
const shellSigns = ";|&<>$`*?~"

type listWord struct {
	fixed  string
	place  string // "" = a fixed word
	folder string
	oneOf  []string
}

func signWords(r rune) string {
	switch r {
	case ';':
		return "a semicolon"
	case '|':
		return "a pipe"
	case '&':
		return "an &"
	case '<', '>':
		return "a redirect"
	case '$':
		return "a $"
	case '`':
		return "a backtick"
	case '*', '?':
		return "a wildcard " + string(r)
	case '~':
		return "a ~"
	}
	return string(r)
}

func parseListLine(line string) ([]listWord, error) {
	bad := func(f string, a ...any) ([]listWord, error) {
		return nil, fmt.Errorf("the line %q: "+f, append([]any{line}, a...)...)
	}
	if len(line) > maxCommandLine {
		return bad("is longer than %d characters", maxCommandLine)
	}
	if !utf8.ValidString(line) || strings.IndexFunc(line, func(r rune) bool { return unicode.IsControl(r) && r != '\t' }) >= 0 {
		return bad("has a control character")
	}
	var out []listWord
	space := func(c byte) bool { return c == ' ' || c == '\t' }
	for i := 0; i < len(line); {
		if space(line[i]) {
			i++
			continue
		}
		if line[i] == '{' {
			end := strings.IndexByte(line[i:], '}')
			if end < 0 || (i+end+1 < len(line) && !space(line[i+end+1])) {
				return bad("a place in braces is a whole argument of its own, with a space before and after it")
			}
			w, err := parsePlace(line[i+1 : i+end])
			if err != nil {
				return bad("%v", err)
			}
			if len(out) == 0 {
				return bad("the program is a fixed word, not a place")
			}
			out, i = append(out, w), i+end+1
			continue
		}
		j := i
		for j < len(line) && !space(line[j]) {
			j++
		}
		word := line[i:j]
		if strings.ContainsAny(word, "{}") {
			return bad("%q is no place this list knows; a place is a whole argument: {file under /folder}, {one of a, b}, {number}, {text} or {database query}", word)
		}
		if k := strings.IndexAny(word, "|;&<>$`\"'\\"); k >= 0 {
			return bad("%q needs a shell (a pipe, redirect, variable or quote). Put it in a script on the host and allow the script", word)
		}
		if len(out) == 0 && strings.Contains(word, "=") {
			return bad("it starts by setting a variable (%s); put that in a script on the host and allow the script", word)
		}
		out, i = append(out, listWord{fixed: word}), j
	}
	return out, nil
}

func parsePlace(in string) (listWord, error) {
	switch {
	case in == placeNumber, in == placeText, in == placeQuery:
		return listWord{place: in}, nil
	case strings.HasPrefix(in, placeFile):
		f := strings.TrimSpace(strings.TrimPrefix(in, placeFile))
		if !strings.HasPrefix(f, "/") || (path.Clean(f) != f && path.Clean(f)+"/" != f) {
			return listWord{}, fmt.Errorf("{file under ...} takes a full folder path without . or .. parts, not %q", f)
		}
		return listWord{place: placeFile, folder: path.Clean(f)}, nil
	case strings.HasPrefix(in, placeOneOf):
		var v []string
		for _, s := range strings.Split(strings.TrimPrefix(in, placeOneOf), ",") {
			if s = strings.TrimSpace(s); s == "" {
				return listWord{}, errors.New("{one of ...} has an empty choice")
			}
			v = append(v, s)
		}
		return listWord{place: placeOneOf, oneOf: v}, nil
	}
	return listWord{}, fmt.Errorf("{%s} is no place this list knows: {file under /folder}, {one of a, b}, {number}, {text} or {database query}", in)
}

// CommandLines is the list as typed in a box, one command per line, blank lines dropped.
func CommandLines(box string) []string {
	var out []string
	for _, l := range strings.Split(box, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return out
}

// CheckCommandList says in words what is wrong with a list, or nil. An empty list is wrong: it never means any command.
func CheckCommandList(lines []string) error {
	if len(lines) == 0 {
		return contract.Refuse(422, "Write at least one allowed command, or choose \"Any command\". An empty list does not mean any command.")
	}
	if len(lines) > maxCommandLines {
		return contract.Refuse(422, "The list has %d lines; at most %d.", len(lines), maxCommandLines)
	}
	for _, l := range lines {
		w, err := parseListLine(l)
		if err == nil && len(w) == 0 {
			err = errors.New("a line of the list is empty")
		}
		if err != nil {
			return contract.Refuse(422, "Not saved: %s.", err)
		}
	}
	return nil
}

// splitCommand is the shell's word splitting with nothing expanded. Whatever would make a shell do more than pass plain words is refused by name.
func splitCommand(cmd string) ([]string, error) {
	if !utf8.ValidString(cmd) {
		return nil, errors.New("the command is not readable text")
	}
	for _, r := range cmd {
		if r == '\n' || r == '\r' {
			return nil, errors.New("the command has a line break")
		}
		if unicode.IsControl(r) {
			return nil, errors.New("the command has a control character")
		}
	}
	var words []string
	var w strings.Builder
	in := false // inside a word, which may be empty ('')
	var quote rune
	escaped := false
	for _, r := range cmd {
		switch {
		case escaped:
			// inside double quotes a backslash quotes only \ and "; $ and ` were refused before this
			if quote == '"' && r != '\\' && r != '"' {
				w.WriteByte('\\')
			}
			w.WriteRune(r)
			escaped = false
		case quote == '\'':
			if r == '\'' {
				quote = 0
			} else {
				w.WriteRune(r)
			}
		case quote == '"':
			switch r {
			case '"':
				quote = 0
			case '\\':
				escaped = true
			case '$', '`':
				return nil, fmt.Errorf("the command has %s inside double quotes", signWords(r))
			default:
				w.WriteRune(r)
			}
		case r == ' ':
			if in {
				words = append(words, w.String())
				w.Reset()
				in = false
			}
		case r == '\'' || r == '"':
			quote, in = r, true
		case r == '\\':
			escaped, in = true, true
		case strings.ContainsRune(shellSigns, r):
			return nil, fmt.Errorf("the command has %s outside quotes", signWords(r))
		default:
			w.WriteRune(r)
			in = true
		}
		// a $ or ` behind a backslash is literal in a shell, but inside double quotes it is refused all the same
		if quote == '"' && escaped == false && (r == '$' || r == '`') {
			return nil, fmt.Errorf("the command has %s inside double quotes", signWords(r))
		}
	}
	if quote != 0 {
		return nil, errors.New("the command has a quote that is not closed")
	}
	if escaped {
		return nil, errors.New("the command ends in a backslash")
	}
	if in {
		words = append(words, w.String())
	}
	if len(words) == 0 {
		return nil, errors.New("the command is empty")
	}
	return words, nil
}

var queryStarts = []string{"SELECT", "SHOW", "DESCRIBE", "EXPLAIN", "WITH"}

// takes says why the argument does not go where the list's word stands, "" when it does.
func (l listWord) takes(a string) string {
	switch l.place {
	case "":
		if a != l.fixed {
			return fmt.Sprintf("must be %q", l.fixed)
		}
	case placeFile:
		under := strings.TrimSuffix(l.folder, "/") + "/"
		if slices.Contains(strings.Split(a, "/"), "..") {
			return "may not have .. in its path"
		}
		if !strings.HasPrefix(a, under) || path.Clean(a) == l.folder {
			return "must be the full path of a file under " + l.folder
		}
	case placeOneOf:
		if !slices.Contains(l.oneOf, a) {
			return "must be one of " + strings.Join(l.oneOf, ", ")
		}
	case placeNumber:
		if a == "" || strings.Trim(a, "0123456789") != "" {
			return "must be a number (digits only)"
		}
	case placeText:
		if strings.HasPrefix(a, "-") {
			return "may not begin with - (it would be an option)"
		}
	case placeQuery:
		q := strings.TrimLeft(a, " ")
		first := q[:len(q)-len(strings.TrimLeftFunc(q, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' }))]
		if !slices.ContainsFunc(queryStarts, func(s string) bool { return strings.EqualFold(s, first) }) {
			return "must be a query beginning " + strings.Join(queryStarts, ", ")
		}
		if strings.Contains(a, `\`) {
			return "may not have a backslash in the query"
		}
		if i := strings.IndexByte(strings.TrimRight(a, " "), ';'); i >= 0 && i != len(strings.TrimRight(a, " "))-1 {
			return "may hold one query only: a ; only as its last character"
		}
	}
	return ""
}

// MatchCommand holds a call's command to the list. The answer is the command to send: the same words, each single-quoted. An error says which rule failed.
func MatchCommand(lines []string, cmd string) (string, error) {
	words, err := splitCommand(cmd)
	if err != nil {
		return "", err
	}
	// the agent's words are written plain: %q would escape a secret, and the stored reason is scrubbed by its plain value
	why, best := fmt.Sprintf("no allowed command starts with \"%s\"", words[0]), -1
	for _, line := range lines {
		l, err := parseListLine(line)
		if err != nil || len(l) == 0 || l[0].fixed != words[0] {
			continue // a line that cannot be read allows nothing
		}
		i, fail := 1, ""
		for ; i < len(l) && i < len(words); i++ {
			if fail = l[i].takes(words[i]); fail != "" {
				break
			}
		}
		if fail == "" && len(l) == len(words) {
			q := make([]string, len(words))
			for j, w := range words {
				q[j] = "'" + strings.ReplaceAll(w, "'", `'\''`) + "'"
			}
			return strings.Join(q, " "), nil
		}
		if i > best {
			best = i
			if fail != "" {
				why = fmt.Sprintf("argument %d (\"%s\") %s", i, words[i], fail)
			} else {
				why = fmt.Sprintf("\"%s\" takes %d arguments in the allowed line %q, not %d", words[0], len(l)-1, line, len(words)-1)
			}
		}
	}
	return "", errors.New(why)
}
