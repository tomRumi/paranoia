package render

import (
	"fmt"
	"os"
	"strings"

	"agent_orchestrator/pkg/contract"
)

// attachmentExt is the file extension of each picture type a chat accepts (pkg/store Sniff): a file is named by what its bytes are, never by what the sender called it.
var attachmentExt = map[string]string{"image/png": "png", "image/jpeg": "jpg", "image/webp": "webp", "image/gif": "gif"}

// attachmentFiles is what a wake's pictures come to: the files of the run's inbox (inbox/attachments/<n>.<ext>, n from 1) and the words that go after the owner's message. The agent
// opens a picture with its own file-read tool on the path, as the Claude CLI and Pi read one. A model that cannot see pictures (provider_models.vision off) is given no file, and the
// words say so, so it tells the owner instead of guessing. No pictures: nothing.
func attachmentFiles(sp contract.WakeSpec, vision bool, model string) (note string, files map[string][]byte, err error) {
	n := len(sp.Attachments)
	if n == 0 {
		return "", nil, nil
	}
	what := fmt.Sprintf("%d pictures", n)
	if n == 1 {
		what = "1 picture"
	}
	if !vision {
		return fmt.Sprintf("\n\nThe owner attached %s to this message, but your model (%s) cannot see pictures, so they are not given to you. Tell the owner that, and answer from the text alone.", what, model), nil, nil
	}
	files = map[string][]byte{}
	var paths []string
	for i, a := range sp.Attachments {
		ext, ok := attachmentExt[a.Mime]
		if !ok {
			return "", nil, fmt.Errorf("attachment %d is of type %q, not a picture a chat accepts", i+1, a.Mime)
		}
		b, err := os.ReadFile(a.Path)
		if err != nil {
			return "", nil, fmt.Errorf("attachment %d cannot be read: %w", i+1, err)
		}
		rel := fmt.Sprintf("attachments/%d.%s", i+1, ext)
		files["inbox/"+rel], paths = b, append(paths, "/inbox/"+rel)
	}
	return fmt.Sprintf("\n\nThe owner attached %s to this message: %s. Open each with your read tool to look at it.", what, strings.Join(paths, ", ")), files, nil
}
