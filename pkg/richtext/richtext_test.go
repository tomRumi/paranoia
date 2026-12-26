package richtext

import (
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"
)

// cpu is the processor time this process has used: what a text costs, whatever else the server runs.
func cpu() time.Duration {
	var u syscall.Rusage
	_ = syscall.Getrusage(syscall.RUSAGE_SELF, &u)
	return time.Duration(u.Utime.Nano() + u.Stime.Nano())
}

func TestFormatsWhatPeopleWrite(t *testing.T) {
	got := string(HTML("# Head\n\n- **bold** and `code <b>`\n- [card](/card/PAR-1)\n- [key](PAR-2) and [not a key](notes/PAR-2)\n\n[site](https://example.org/a?b=1&c=2)\n\n|a|b|\n|-|-|\n|1|2|\n\n```\nx < y\n```\n"))
	for _, want := range []string{"<h1>Head</h1>", "<li><strong>bold</strong> and <code>code &lt;b&gt;</code></li>", `<a href="/card/PAR-1">card</a>`, `<a href="/card/PAR-2">key</a> and not a key`, `<a href="https://example.org/a?b=1&amp;c=2">site</a>`, "<td>1</td>", "x &lt; y"} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in:\n%s", want, got)
		}
	}
}

// What an agent writes never becomes a tag, an attribute or an address of its own choice: only these tags come out, and only these two attributes.
func TestNothingAnAgentWritesBecomesItsOwnHTML(t *testing.T) {
	tag := regexp.MustCompile(`<[^>]*>`)
	ok := regexp.MustCompile(`^</?(h[1-6]|p|ul|ol|li|strong|em|code|pre|blockquote|hr|br|table|thead|tbody|tr|th|td)( /)?>$|^</a>$|^<a href="(https?://|/[^/])[^"<>]*"( title="[^"<>]*")?>$|^<ol start="[0-9]+">$|^<code class="language-[^"<>]*">$|^<t[hd] style="text-align:(left|right|center)">$`)
	for _, s := range []string{
		"<script>alert(1)</script>", "a <img src=x onerror=alert(1)> b", "<svg/onload=alert(1)>", "<a href=\"javascript:alert(1)\">x</a>", "<!-- x --><b onclick=y>z</b>",
		"[x](javascript:alert(1))", "[x](JaVaScRiPt:alert(1))", "[x](java\tscript:alert(1))", "[x](&#106;avascript:alert(1))", "[x](data:text/html,<script>1</script>)", "[x](vbscript:x)", "[x](file:///etc/passwd)",
		"[x](//evil.example/a)", "[x](/\\evil.example)", "[x](https:evil)", "[x](https://a.b/\"onmouseover=\"alert(1))", "[x](https://a.b 'q\" onclick=\"y')", "[x](https://a.b \"<img src=x>\")",
		"![x](https://evil.example/p.png)", "![a<b>](javascript:x)", "[![x](https://e.x/p.png)](javascript:y)", "<javascript:alert(1)>", "<mailto:a@b.c>", "<https://ok.example/\"x>",
		"[x][r]\n\n[r]: javascript:alert(1)", "```\"><script>\nx\n```", "|<script>|\n|:-:|\n|<b>|", "**<b", "7. a\n8. <i>", "&lt;script&gt;",
		"[x](/&#47;evil.example)", "[x](/&sol;evil.example)", "[x](/&amp;#47;evil.example)", "[x](&#47;&#47;evil.example)", "[x](/\\/evil.example)", "<div>\n<script>x</script>\n</div>",
	} {
		got := string(HTML(s))
		for _, g := range tag.FindAllString(got, -1) {
			if !ok.MatchString(g) {
				t.Errorf("%q gives the tag %q in:\n%s", s, g, got)
			}
		}
		if rest := tag.ReplaceAllString(got, ""); strings.ContainsAny(rest, "<>") {
			t.Errorf("%q leaves a bare angle bracket: %q", s, rest)
		}
	}
}

func TestAnImageIsItsText(t *testing.T) {
	if got := string(HTML("see ![the *plan*](https://e.example/p.png) now")); got != "<p>see the <em>plan</em> now</p>\n" {
		t.Error(got)
	}
}

// Words in angle brackets are words: they are shown, escaped, and a single line break stays one.
func TestWhatLooksLikeHTMLIsShownAsText(t *testing.T) {
	for in, want := range map[string]string{
		"run <name> now":      "<p>run &lt;name&gt; now</p>\n",
		"<tag>\nkept\n</tag>": "<p>&lt;tag&gt;<br>\nkept<br>\n&lt;/tag&gt;</p>\n",
		"first line\nsecond":  "<p>first line<br>\nsecond</p>\n",
	} {
		if got := string(HTML(in)); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
	if got := string(HTML("<div>\nwords here\n</div>")); !strings.Contains(got, "words here") || strings.Contains(got, "<div") {
		t.Errorf("a block of HTML is shown, escaped: %q", got)
	}
}

// A text is formatted at every view of a page, so none may cost much, whoever wrote it: the shapes that were found to cost gigabytes or many seconds are shown as they were written.
func TestNoTextCostsMuch(t *testing.T) {
	table := func(n int) string {
		return strings.Repeat("|h", n) + "|\n" + strings.Repeat("|-", n) + "|\n" + strings.Repeat("|x|\n", n)
	}
	for name, s := range map[string]string{
		"a table filled up to its widest row": table(1000), "a wide table of few rows": table(3000)[:18000], "rows without a bar": strings.Repeat("|h", 1000) + "|\n" + strings.Repeat("|-", 1000) + "|\n" + strings.Repeat("x\n", 8000), "a delimiter row without outer bars": strings.Repeat("h|", 1500) + "h\n" + strings.Repeat("-|", 1500) + "-\n" + strings.Repeat("x\n", 8000), "a table in a quote": "> " + strings.Repeat("|h", 1000) + "|\n> " + strings.Repeat("|-", 1000) + "|\n" + strings.Repeat("> x\n", 5000), "a table in a list": "- " + strings.Repeat("|h", 1000) + "|\n  " + strings.Repeat("|:-:", 1000) + "|\n" + strings.Repeat("  x\n", 5000), "lists inside lists": strings.Repeat("- ", 15000) + "x", "quotes inside quotes": strings.Repeat("> ", 15000) + "x",
		"quotes without spaces": strings.Repeat(">", 30000) + "x", "numbered lists inside each other": strings.Repeat("1. ", 10000) + "x", "open brackets": strings.Repeat("[", 15000) + strings.Repeat("]", 15000),
		"open emphasis": strings.Repeat("*a ", 10000), "backticks": strings.Repeat("`a``", 7000), "links": strings.Repeat("[a](", 8000), "definitions": strings.Repeat("[a]: /b\n", 3500) + strings.Repeat("[a]", 100), "a megabyte": strings.Repeat("word ", 200000),
	} {
		t0 := cpu()
		got := HTML(s)
		if d := cpu() - t0; d > 2*time.Second || len(got) > 40*len(s)+1000 {
			t.Errorf("%s: %d bytes became %d in %s of processor time", name, len(s), len(got), d)
		}
	}
	for name, s := range map[string]string{"a line of dashes": strings.Repeat("-", 200) + "\n", "a real table": "|a|b|c|\n|-|-|-|\n" + strings.Repeat("|1|2|3|\n", 300), "a long text with a table and code full of bars": strings.Repeat("words of a scope\n", 700) + "\n|a|b|\n|-|-|\n|1|2|\n\n    a || b | c | d | e | f | g | h | i | j | k | l | m | n | o | p | q | r | s | t | u | v | w | x | y | z | a | b | c | d\n", "a list of four levels": "- a\n  - b\n    - c\n      - d\n"} {
		if strings.HasPrefix(string(HTML(s)), "<pre>") {
			t.Errorf("%s is not formatted", name)
		}
	}
}
