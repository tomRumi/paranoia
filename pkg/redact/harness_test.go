package redact

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// fn-envsecrets-fix 2, 3, 5: the harness's redact_filter (harness/lib/common.sh) driven with a /run/secrets of tool credential files: a value as written, one with a final newline, a
// multi-line one (each line is masked: the filter reads line by line), each also as JSON, percent-encoded and base64 at a 3-byte boundary. Its output is the Go rule's (Forms) line for
// line, so the two copies of one rule cannot drift apart. A dotfile there is not seen by the glob (why pkg/domain/environment SecretFileName refuses such a name).
func TestHarnessRedactFilterMasksTheToolCredentialFiles(t *testing.T) {
	for _, tool := range []string{"bash", "jq"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Fatalf("the harness's filter needs %s (every tool image has it): %v", tool, err)
		}
	}
	lib, _ := filepath.Abs("../../harness/lib/common.sh")
	dir := t.TempDir()
	const plain, nl, short = "tool-PASS/0815 x&y=z", "second-Secret-4711", "abc1234"
	pem := "-----BEGIN TEST KEY-----\nMIIBOgIBAAJBAKj34GkxFhD9\nZ0zb5lTqWQ29sA1PG4dTiR\n-----END TEST KEY-----\n"
	hidden := "dotfile-VALUE-never-seen"
	for f, v := range map[string]string{"admin-password": plain, "token": nl + "\n", "key.pem": pem, "pin": short, ".hidden": hidden} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte(v), 0o400); err != nil {
			t.Fatal(err)
		}
	}
	js := func(s string) string { b, _ := json.Marshal(s); return string(b[1 : len(b)-1]) }
	b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	pemLines := strings.Split(strings.TrimSuffix(pem, "\n"), "\n")
	in := []string{
		"pass " + plain + " end",
		`{"text":"` + js(plain) + `"}`,
		"https://x.test/login?p=" + uriEscape(plain),
		"Authorization: Basic " + b64(plain),
		"b64 at a boundary: " + b64("abc"+plain+"tail"),
		"token=" + nl,
		"line " + pemLines[1],
		"line " + pemLines[2] + " and " + pemLines[3],
		"short " + short,
		"dotfile " + hidden,
	}
	cmd := exec.Command("bash", "-c", `source "$1"; redact_filter`, "x", lib)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "FACTORY_SECRETS_DIR=" + dir}
	cmd.Stdin = strings.NewReader(strings.Join(in, "\n") + "\n")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("redact_filter: %v: %s", err, out)
	}
	got := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
	set := New(plain, nl+"\n", pem, short)
	if len(got) != len(in) {
		t.Fatalf("redact_filter gave %d lines for %d:\n%s", len(got), len(in), out)
	}
	for i, l := range in {
		want, _ := set.String(l)
		if got[i] != want {
			t.Errorf("line %d: the harness wrote %q, the Go rule %q", i, got[i], want)
		}
	}
	all := string(out)
	for _, v := range []string{plain, js(plain), uriEscape(plain), b64(plain)[:len(plain)/3*4], nl, pemLines[1], pemLines[2], pemLines[3]} {
		if strings.Contains(all, v) {
			t.Errorf("%q is still in the output:\n%s", v, all)
		}
	}
	if !strings.Contains(all, "short "+short) {
		t.Errorf("a value under MinLen is left alone (it is named in the secret.used row instead): %s", all)
	}
	if !strings.Contains(all, "dotfile "+hidden) {
		t.Errorf("control: the glob does not see a dotfile, so such a file name must be refused (pkg/domain/environment SecretFileName): %s", all)
	}
}
