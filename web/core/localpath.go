package core

import (
	"net/url"
	"strings"
	"unicode"
)

// localPathMax bounds the address: decoding it over and over takes time that grows with the square of its length.
const localPathMax = 2000

// LocalPath is n when it is a path of this Paranoia that a page may redirect to after an action, else "". Every page that takes a next address asks here.
func LocalPath(n string) string {
	path := n
	if i := strings.IndexAny(n, "?#"); i >= 0 {
		path = n[:i]
	}
	if len(n) > localPathMax || !localForm(n) {
		return ""
	}
	// A path that is another site's once decoded is refused too, however often it was encoded.
	for {
		plain, err := url.PathUnescape(path)
		if err != nil || !localForm(plain) {
			return ""
		}
		if plain == path {
			return n
		}
		path = plain
	}
}

// localForm: it starts with one slash, and holds no backslash (a browser reads it as a slash) or control character (a browser drops a tab or a line break).
func localForm(s string) bool {
	return strings.HasPrefix(s, "/") && !strings.HasPrefix(s, "//") && !strings.Contains(s, `\`) && strings.IndexFunc(s, unicode.IsControl) < 0
}
