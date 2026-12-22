package environment

import (
	"regexp"
	"strings"
	"testing"

	"agent_orchestrator/pkg/domain/environment"
	"agent_orchestrator/pkg/imagebuild"
)

var tags = regexp.MustCompile(`(?s)<(script|style)[^>]*>.*?</(script|style)>|<[^>]+>`)

func visible(html string) string { return tags.ReplaceAllString(html, " ") }

// Journey 3, step 3.7: "No problems" never shows while the image is unchecked or lacks what the harnesses need; each such problem links to the Image page. A checked image with all of it
// says No problems.
func TestThePlanPageIsNotGreenWhileTheImageIsUnchecked(t *testing.T) {
	s := newSite(t)
	s.st.PutImageNeeds("bash", "jq")
	s.st.PutImageCheck("sha256:test", nil)
	_, page, _ := s.do(t, "member", "GET", "/projects/demo/environment/plan", nil)
	if strings.Contains(page, `id="plan-no-problems"`) || !strings.Contains(page, `id="plan-problems"`) {
		t.Fatalf("an unchecked image shows No problems:\n%s", page)
	}
	if !strings.Contains(page, "has not been checked") || !strings.Contains(page, `href="/projects/demo/environment/image"`) {
		t.Errorf("the problem does not say so or does not link to the Image page")
	}
	s.st.PutImageCheck("sha256:test", &environment.ImageCheck{Probed: []string{"bash", "jq"}, Missing: []string{"jq"}})
	if _, page, _ = s.do(t, "member", "GET", "/projects/demo/environment/plan", nil); strings.Contains(page, `id="plan-no-problems"`) || !strings.Contains(page, "lacks jq") {
		t.Errorf("an image that lacks jq shows No problems:\n%s", page)
	}
}

// The owner's text has no node id: a step is its name ("Write scope"), never "n3"; a long image reference wraps instead of running past the screen (390 px).
func TestThePlanPageShowsNoNodeIdAndWrapsTheImage(t *testing.T) {
	s := newSite(t)
	s.st.PutImageCheck("sha256:test", &environment.ImageCheck{})
	_, page, _ := s.do(t, "member", "GET", "/projects/demo/environment/plan", nil)
	if m := regexp.MustCompile(`\bn\d{1,2}\b`).FindString(visible(page)); m != "" {
		t.Errorf("the plan page shows the node id %q", m)
	}
	if !strings.Contains(page, "Write scope") || !strings.Contains(page, "Build") {
		t.Errorf("a step is not shown by its name")
	}
	if !regexp.MustCompile(`class="font-monospace text-break"[^>]*>localhost/test`).MatchString(page) {
		t.Errorf("the image reference is not in a wrapping box:\n%s", page)
	}
}

// The Environment page opens with a summary of what is set and what is missing, each missing part a link to its field, in plain words.
func TestTheEnvironmentPageStartsWithWhatIsSetAndWhatIsMissing(t *testing.T) {
	s := newSite(t)
	s.st.PutImageNeeds("bash", "jq")
	s.st.PutImageCheck("sha256:test", nil)
	_, page, _ := s.do(t, "owner", "GET", "/projects/demo/container", nil)
	i := strings.Index(page, `id="env-summary"`)
	if i < 0 || i > strings.Index(page, `id="env-form"`) {
		t.Fatalf("no summary above the form:\n%s", page)
	}
	sum := page[i:strings.Index(page, `id="env-form"`)]
	for _, want := range []string{`href="/projects/demo/environment/image"`, `href="#env-slots"`, "Tool servers", "has not been checked"} {
		if !strings.Contains(sum, want) {
			t.Errorf("the summary lacks %q:\n%s", want, sum)
		}
	}
}

// The words of the page are the owner's: no "Egress", "digest", "ro/rw" or slot name in mono without explanation.
func TestTheEnvironmentPageUsesPlainWords(t *testing.T) {
	s := newSite(t)
	_, page, _ := s.do(t, "owner", "GET", "/projects/demo/container", nil)
	_, web, _ := s.do(t, "owner", "GET", "/projects/demo/websites", nil)
	text := visible(page + web)
	for _, bad := range []string{"Egress", "digest", "ro for read-only runs", "ro, rw or both", "env-slots\">The slots"} {
		if strings.Contains(text, bad) {
			t.Errorf("the page still says %q", bad)
		}
	}
	for _, want := range []string{"Websites the agents may open", "read-only", "read-write", "which tool server answers"} {
		if !strings.Contains(strings.ToLower(text), strings.ToLower(want)) {
			t.Errorf("the page does not say %q", want)
		}
	}
	if m := regexp.MustCompile(`\bn\d{1,2}\b`).FindString(text); m != "" {
		t.Errorf("the page shows the node id %q", m)
	}
}

// Journey 3, step 3.7 (run b): the image build FAILED (no disk), so the image lacks bash and jq. The page says that once, in plain words, with where to act and a Retry; it does
// not list "the image lacks bash, jq" under every step.
func TestAFailedImageBuildIsOneFindingThatNamesItsCause(t *testing.T) {
	s := newSite(t)
	s.st.PutImageNeeds("bash", "jq")
	s.st.PutImageCheck("sha256:test", &environment.ImageCheck{Probed: []string{"bash", "jq"}, Missing: []string{"bash", "jq"}})
	s.st.PutImageBuild("demo", &environment.ImageBuild{ID: 1, Status: environment.BuildFailed, Reason: "The image could not be built: it needs about 20 GB of free disk and the server has 4.3 GB. Free some disk, or lower the build disk limit on the Limits page."})
	_, page, _ := s.do(t, "owner", "GET", "/projects/demo/environment/plan", nil)
	if n := strings.Count(visible(page), "The image could not be built"); n != 1 { // the workflow has more than one step: the finding is the project's, said once
		t.Fatalf("a failed build shows %d findings on the plan page, want 1:\n%s", n, visible(page))
	}
	for _, want := range []string{"The image could not be built", "4.3 GB", `href="/projects/demo/environment/image"`, `action="/projects/demo/environment/image/retry"`, "Retry"} {
		if !strings.Contains(page, want) {
			t.Errorf("the finding lacks %q", want)
		}
	}
	if !strings.Contains(visible(page), "A problem of the whole project is listed first; the others in their step's block.") || strings.Contains(visible(page), "Each is listed first in its step's block") {
		t.Errorf("the plan page does not say where a project-wide problem is listed:\n%s", visible(page))
	}
	if strings.Contains(visible(page), "lacks bash") || !strings.Contains(page, `id="plan-problems"`) || strings.Count(page, `id="plan-retry"`) != 1 {
		t.Errorf("the symptom is still listed, or Retry is not there exactly once:\n%s", visible(page))
	}
	_, env, _ := s.do(t, "owner", "GET", "/projects/demo/container", nil)
	sum := env[strings.Index(env, `id="env-summary"`):strings.Index(env, `id="env-form"`)]
	if strings.Count(sum, "could not be built") != 1 || strings.Contains(sum, "lacks bash") {
		t.Errorf("the Environment summary: want the cause once and no symptom:\n%s", visible(sum))
	}
}

// Run h, step 3.7: a build whose unit failed with no exit status is the same finding as the disk refusal: said once, in words that begin with what happened and say what to do,
// with the link to the Image page's builds and Retry. Every reason the builder writes (imagebuild.Reconcile) goes through this path.
func TestABuildThatEndedWithoutAnExitStatusHasTheLinkAndRetry(t *testing.T) {
	s := newSite(t)
	s.st.PutImageNeeds("bash", "curl")
	s.st.PutImageCheck("sha256:test", &environment.ImageCheck{Probed: []string{"bash", "curl"}, Missing: []string{"curl"}})
	s.st.PutImageBuild("demo", &environment.ImageBuild{ID: 1, Status: environment.BuildFailed, Reason: imagebuild.ReasonNoStatus})
	_, page, _ := s.do(t, "owner", "GET", "/projects/demo/environment/plan", nil)
	text := visible(page)
	for _, want := range []string{"The image could not be built: the build stopped before it finished", "open it on the Image page, then Retry", "Container → Image → Builds"} {
		if !strings.Contains(text, want) {
			t.Errorf("the finding lacks %q:\n%s", want, text)
		}
	}
	if strings.Count(text, "The image could not be built") != 1 || strings.Contains(text, "built: The image could not be built") || strings.Contains(text, "lacks curl") {
		t.Errorf("the finding is not said once as the cause:\n%s", text)
	}
	for _, want := range []string{`href="/projects/demo/environment/image"`, `action="/projects/demo/environment/image/retry"`} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
}
