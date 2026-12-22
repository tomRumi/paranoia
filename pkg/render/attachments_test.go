package render

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agent_orchestrator/pkg/contract"
)

// A chat turn's pictures are files of the run's inbox (/inbox/attachments/<n>.<ext>, named by their type, never by what the sender called them) and the message names the paths: the
// agent opens them with its own file-read tool, as the Claude CLI reads a picture. A model that cannot see pictures is given no file; the message says so in words.
func TestPicturesAreHandedToAModelThatSeesAndOthersAreToldTheyCannot(t *testing.T) {
	d := t.TempDir()
	write := func(n, body string) string {
		p := filepath.Join(d, n)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	sp := contract.WakeSpec{Attachments: []contract.Attachment{
		{Name: "../../etc/passwd", Mime: "image/png", Path: write("a", "PNGDATA")},
		{Name: "photo.JPG", Mime: "image/jpeg", Path: write("b", "JPGDATA")},
	}}
	note, files, err := attachmentFiles(sp, true, "claude-opus-5-5")
	if err != nil {
		t.Fatal(err)
	}
	if string(files["inbox/attachments/1.png"]) != "PNGDATA" || string(files["inbox/attachments/2.jpg"]) != "JPGDATA" || len(files) != 2 {
		t.Errorf("files named by their type: %v", files)
	}
	for _, want := range []string{"2 pictures", "/inbox/attachments/1.png", "/inbox/attachments/2.jpg", "read tool"} {
		if !strings.Contains(note, want) {
			t.Errorf("the note lacks %q:\n%s", want, note)
		}
	}
	if strings.Contains(note, "passwd") {
		t.Errorf("the sender's file name must not reach a path or the prompt:\n%s", note)
	}
	note, files, err = attachmentFiles(sp, false, "deepseek-chat")
	if err != nil || len(files) != 0 || !strings.Contains(note, "deepseek-chat") || !strings.Contains(note, "cannot see") || strings.Contains(note, "/inbox/attachments") {
		t.Errorf("no vision: no file, and the words say why: %v %v\n%s", err, files, note)
	}
	if note, files, err = attachmentFiles(contract.WakeSpec{}, true, "m"); note != "" || files != nil || err != nil {
		t.Errorf("no pictures, nothing said: %q %v %v", note, files, err)
	}
	one := contract.WakeSpec{Attachments: sp.Attachments[:1]}
	if note, _, _ = attachmentFiles(one, true, "m"); !strings.Contains(note, "1 picture ") && !strings.Contains(note, "1 picture.") {
		t.Errorf("one picture is said in the singular:\n%s", note)
	}
	if _, _, err := attachmentFiles(contract.WakeSpec{Attachments: []contract.Attachment{{Name: "x", Mime: "text/html", Path: write("c", "x")}}}, true, "m"); err == nil {
		t.Error("a file that is no picture is refused")
	}
}
