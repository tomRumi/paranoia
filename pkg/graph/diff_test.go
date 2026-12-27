package graph

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func diffBase() *Graph {
	return &Graph{Schema: 1,
		Implicit: map[string]ImplicitStage{"backlog": {Key: "backlog", Name: "Backlog"}},
		Nodes:    []Node{{ID: "n1", Type: Trigger}, {ID: "n2", Type: Agent, Cfg: Cfg{Name: "Build", Agent: "engineer"}}},
		Edges:    []Edge{{From: "n1", To: "n2", Kind: Next}},
		Moves:    map[string][][2]string{"engineer": {{"a", "b"}}},
	}
}

// other is a value unlike the zero value of t.
func other(t reflect.Type) reflect.Value {
	v := reflect.New(t).Elem()
	switch t.Kind() {
	case reflect.String:
		v.SetString("zz")
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int:
		v.SetInt(7)
	case reflect.Slice:
		v.Set(reflect.Append(v, other(t.Elem())))
	case reflect.Struct:
		v.Field(0).Set(other(t.Field(0).Type))
	default:
		panic("no other value for " + t.String())
	}
	return v
}

// Every setting of a step is named when it changes and when a step is added with it. Env and TimeoutMinutes are read from old versions only and never written, so no save can change them.
func TestDiffNamesEveryStepSetting(t *testing.T) {
	ct := reflect.TypeOf(Cfg{})
	for i := range ct.NumField() {
		f := ct.Field(i)
		if f.Name == "Env" || f.Name == "TimeoutMinutes" {
			continue
		}
		key, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		b := diffBase()
		reflect.ValueOf(&b.Nodes[1].Cfg).Elem().Field(i).Set(other(f.Type))
		if got := strings.Join(Diff(diffBase(), b), "\n"); !strings.Contains(got, key+" ") {
			t.Errorf("a change of %s is not named: %q", f.Name, got)
		}
		added := Node{ID: "n9", Type: Gate}
		reflect.ValueOf(&added.Cfg).Elem().Field(i).Set(other(f.Type))
		b = diffBase()
		b.Nodes = append(b.Nodes, added)
		got := Diff(diffBase(), b)
		if len(got) != 1 || !strings.HasPrefix(got[0], "added gate n9") || (key != "name" && !strings.Contains(got[0], " with "+key+" ")) {
			t.Errorf("an added step with %s: %q", f.Name, got)
		}
	}
}

func TestDiffSaysEveryKindOfChangeAndNothingWhenTheSame(t *testing.T) {
	if d := Diff(diffBase(), diffBase()); len(d) != 0 {
		t.Fatalf("the same graph: %q", d)
	}
	for _, c := range []struct {
		name   string
		change func(*Graph)
		want   string
	}{
		{"schema", func(g *Graph) { g.Schema = 2 }, "schema 1 became 2"},
		{"type", func(g *Graph) { g.Nodes[1].Type = Gate }, "type agent became gate"},
		{"x", func(g *Graph) { g.Nodes[1].X = 1 }, "moved on the canvas"},
		{"y", func(g *Graph) { g.Nodes[1].Y = 1 }, "moved on the canvas"},
		{"removed step", func(g *Graph) { g.Nodes = g.Nodes[:1] }, "removed agent n2"},
		{"step order", func(g *Graph) { g.Nodes[0], g.Nodes[1] = g.Nodes[1], g.Nodes[0] }, "steps are listed in another order"},
		{"redrawn only", func(g *Graph) { g.Edges[0].Route = json.RawMessage(`[[1,2]]`) }, "redrawn connection n1 to n2 (next)"},
		{"doubled", func(g *Graph) { g.Edges = append(g.Edges, g.Edges[0]) }, "added connection n1 to n2 (next) (it is there 2 times now)"},
		{"loop", func(g *Graph) { g.Edges[0].Loop = true }, "a loop (was:"},
		{"decision", func(g *Graph) { g.Edges[0].Decision = "d" }, "decision d (was:"},
		{"other kind", func(g *Graph) { g.Edges[0].Kind = Back }, "removed connection n1 to n2 (next)"},
		{"a move", func(g *Graph) { g.Moves["engineer"] = append(g.Moves["engineer"], [2]string{"b", "c"}) }, "engineer may now move b > c"},
		{"a move twice", func(g *Graph) { g.Moves["engineer"] = append(g.Moves["engineer"], [2]string{"a", "b"}) }, "written differently"},
		{"an empty row", func(g *Graph) { g.Moves["tester"] = [][2]string{} }, "moves of tester"},
		{"implicit", func(g *Graph) { g.Implicit["other"] = ImplicitStage{Key: "other"} }, "the other stage changed"},
		{"implicit owners", func(g *Graph) {
			g.Implicit["backlog"] = ImplicitStage{Key: "backlog", Name: "Backlog", Owners: []string{"x"}}
		}, "the backlog stage changed"},
	} {
		b := diffBase()
		c.change(b)
		if got := strings.Join(Diff(diffBase(), b), "\n"); !strings.Contains(got, c.want) {
			t.Errorf("%s: %q lacks %q", c.name, got, c.want)
		}
	}
}
