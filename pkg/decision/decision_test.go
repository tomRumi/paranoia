package decision

import (
	"encoding/json"
	"testing"
)

// A label is posted back by a form button. A browser rewrites a line break inside a value, so the label must be one plain line or its button never matches.
func TestALabelIsOneLineSoItsButtonCanBePicked(t *testing.T) {
	for name, raw := range map[string]string{
		"the whole form": `{"options":[{"label":" Keep\r\n it "},{"label":"Drop\tit"}],"recommended":"Keep\nit"}`,
		"plain words":    `[" Keep\nit","Drop  it "]`,
	} {
		d := Parse([]byte(raw))
		if got := d.Labels(); len(got) != 2 || got[0] != "Keep it" || got[1] != "Drop it" {
			t.Errorf("%s: labels %q", name, got)
		}
		if name == "the whole form" && d.Recommended != "Keep it" {
			t.Errorf("%s: recommended %q", name, d.Recommended)
		}
	}
	var d Decision
	if err := json.Unmarshal([]byte(`{"options":[{"label":"a b"},{"label":"a\nb"}]}`), &d); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, m := range d.Missing(false) {
		found = found || m == "option 2: label (another option has the same)"
	}
	if !found {
		t.Errorf("two labels that read the same are not refused: %q", d.Missing(false))
	}
}
