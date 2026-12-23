// Package richtext turns the Markdown that people and agents write into HTML a page may show as it is. The text is data from an agent: what looks like HTML is shown as the words it
// is, never as tags, a link goes to http, https or a page of this app, an image is its alternative text, and a single line break stays one.
package richtext

import (
	"bytes"
	"html/template"
	"net/url"
	"regexp"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/renderer"
	"github.com/yuin/goldmark/renderer/html"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

var md = goldmark.New(goldmark.WithExtensions(extension.Table), goldmark.WithParserOptions(parser.WithASTTransformers(util.Prioritized(narrow{}, 1000))),
	goldmark.WithRendererOptions(html.WithHardWraps(), renderer.WithNodeRenderers(util.Prioritized(asText{}, 100))))

// The bounds of one text. It is formatted again at every view of a page, and an agent wrote it: a table fills every short row up to its widest (16 KB of source became 40 MB of page and a
// gigabyte of memory), and lists or quotes inside each other cost the square of their depth. What people write is far below all three.
const (
	maxBytes = 32 << 10
	maxCells = 20000 // lines of the text times the cells of its widest table
	maxDepth = 50    // characters of the list and quote marks that open one line
)

// HTML is the text as formatted HTML. A text over the bounds, or one that cannot be converted, is shown as it was written.
func HTML(s string) template.HTML {
	var b bytes.Buffer
	if costly(s) || md.Convert([]byte(s), &b) != nil {
		return template.HTML("<pre>" + template.HTMLEscapeString(s) + "</pre>")
	}
	return template.HTML(b.String())
}

// opens is what opens a line: the marks of quotes and list items, each inside the one before it.
var opens = regexp.MustCompile(`^(?:[ \t]*(?:>|(?:[-*+]|[0-9]{1,9}[.)])[ \t]))+`)

func costly(s string) bool {
	if len(s) > maxBytes {
		return true
	}
	lines, widest := 0, 0
	for l := range strings.Lines(s) {
		lines++
		mark := opens.FindString(l)
		if len(strings.Join(strings.Fields(mark), "")) > maxDepth {
			return true
		}
		// The row of dashes under a table's head says how many cells every row gets, and every line after it can be a row, with or without a bar.
		if row := l[len(mark):]; strings.Contains(row, "-") && strings.Trim(row, " \t\r\n|:-") == "" {
			widest = max(widest, strings.Count(row, "|")+1)
		}
	}
	return lines*widest > maxCells
}

type narrow struct{}

// Transform replaces every image, and every link that leads somewhere else than allowed, by its own text.
func (narrow) Transform(doc *ast.Document, r text.Reader, _ parser.Context) {
	var out []ast.Node
	ast.Walk(doc, func(n ast.Node, in bool) (ast.WalkStatus, error) {
		if in {
			switch x := n.(type) {
			case *ast.Image:
				out = append(out, n)
			case *ast.Link:
				if dest, ok := address(x.Destination); ok {
					x.Destination = dest
				} else {
					out = append(out, n)
				}
			case *ast.AutoLink:
				if !allowed(string(x.URL(r.Source()))) {
					out = append(out, n)
				}
			}
		}
		return ast.WalkContinue, nil
	})
	for _, n := range out {
		p := n.Parent()
		if a, ok := n.(*ast.AutoLink); ok {
			p.InsertBefore(p, n, ast.NewString([]byte(template.HTMLEscapeString(string(a.Label(r.Source()))))))
		}
		for c := n.FirstChild(); c != nil; c = n.FirstChild() {
			p.InsertBefore(p, n, c)
		}
		p.RemoveChild(p, n)
	}
}

var cardKey = regexp.MustCompile(`^[A-Z][A-Z0-9]{0,9}-[0-9]{1,9}$`)

// address is the link's address as the renderer will write it, with entities and escapes resolved, when that is an allowed one. The check has to read what the browser gets: "/&#47;host"
// as written is a path of this app, and as written out it is another site.
// A card's key alone ("PAR-1"), which agents write as an address, is that card's page.
func address(dest []byte) ([]byte, bool) {
	if cardKey.Match(dest) {
		return append([]byte("/card/"), dest...), true
	}
	for range 4 {
		next := util.URLEscape(dest, true)
		if bytes.Equal(next, dest) {
			return dest, allowed(string(dest))
		}
		if !allowed(string(dest)) {
			break
		}
		dest = next
	}
	return nil, false
}

// asText writes raw HTML, in a line or as a block, as escaped words: "run <name> now" keeps its name.
type asText struct{}

func (asText) RegisterFuncs(reg renderer.NodeRendererFuncRegisterer) {
	reg.Register(ast.KindRawHTML, func(w util.BufWriter, src []byte, n ast.Node, in bool) (ast.WalkStatus, error) {
		if in {
			for _, seg := range n.(*ast.RawHTML).Segments.Sliced(0, n.(*ast.RawHTML).Segments.Len()) {
				template.HTMLEscape(w, seg.Value(src))
			}
		}
		return ast.WalkSkipChildren, nil
	})
	reg.Register(ast.KindHTMLBlock, func(w util.BufWriter, src []byte, n ast.Node, in bool) (ast.WalkStatus, error) {
		if !in {
			return ast.WalkContinue, nil
		}
		x := n.(*ast.HTMLBlock)
		var b []byte
		for i := range x.Lines().Len() {
			seg := x.Lines().At(i)
			b = append(b, seg.Value(src)...)
		}
		if x.HasClosure() {
			b = append(b, x.ClosureLine.Value(src)...)
		}
		w.WriteString("<p>" + strings.ReplaceAll(template.HTMLEscapeString(strings.TrimRight(string(b), "\n")), "\n", "<br>\n") + "</p>\n")
		return ast.WalkContinue, nil
	})
}

// allowed: an http or https address with a host, or a path of this app ("/card/PAR-1", never "//host", which a browser reads as another site).
func allowed(dest string) bool {
	u, err := url.Parse(dest)
	if err != nil || strings.ContainsAny(dest, "\\\t\r\n") {
		return false
	}
	switch u.Scheme {
	case "http", "https":
		return u.Host != ""
	case "":
		return u.Host == "" && strings.HasPrefix(dest, "/") && !strings.HasPrefix(dest, "//")
	}
	return false
}
