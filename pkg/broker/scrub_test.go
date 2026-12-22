package broker

import (
	"encoding/json"
	"strings"
	"testing"
)

// A secret is found and removed by its value, not by its bytes in the JSON text: a value with a quote, a backslash, an HTML character or a non-ASCII letter is written escaped in the
// arguments (and a client may escape any character as \uXXXX), so matching the raw text lets it through to the memory and into the stored row.
func TestASecretIsFoundByItsValueHoweverTheJSONWritesIt(t *testing.T) {
	for _, c := range []struct{ secret, args string }{
		{`plain-ascii-key-123`, `{"text":"the key is pl\u0061in-ascii-key-123"}`},
		{`pa"ss\word-0042`, `{"text":"the key is pa\"ss\\word-0042"}`},
		{`tok<en>&amp-0042`, `{"text":"the key is tok\u003cen\u003e\u0026amp-0042"}`},
		{`jelszó-ÁRVÍZ-0042`, `{"text":"the key is jelsz\u00f3-\u00c1RV\u00cdZ-0042"}`},
		{`plain-ascii-key-123`, `{"text":"the key is pl\u0061in-ascii-key-123"}`},
		{`plain-ascii-key-123`, `{"plain-ascii-key-123":["nested", {"deeper": "plain-ascii-key-123"}]}`},
	} {
		out, found := scrubSecrets([]byte(c.args), []string{c.secret})
		if !found {
			t.Errorf("%s: the secret %q was not found", c.args, c.secret)
		}
		var v any
		if err := json.Unmarshal(out, &v); err != nil {
			t.Errorf("%s: the stored text is not JSON: %s", c.args, out)
		}
		if b, _ := json.Marshal(v); strings.Contains(string(b), c.secret) || strings.Contains(string(out), c.secret) || !strings.Contains(string(out), "[redacted]") {
			t.Errorf("%s: the stored text keeps the secret: %s", c.args, out)
		}
	}
	out, found := scrubSecrets([]byte(`{"n":12,"ok":true,"text":"nothing here"}`), []string{"plain-ascii-key-123"})
	if found || string(out) != `{"n":12,"ok":true,"text":"nothing here"}` {
		t.Errorf("text without a secret is kept as it is: %s %v", out, found)
	}
}
