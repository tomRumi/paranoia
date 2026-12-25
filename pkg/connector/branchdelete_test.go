package connector

import (
	"testing"
)

// A merged card branch is deleted by the merge itself (the owner rule of 2026-11-23: what a card made is gone when it is Done). The base branch and a branch another open request still uses stay.

func forgejoMerged(t *testing.T, f *fakeForgejo, card string) map[string]any {
	t.Helper()
	_, call := f.runner(t)
	f.autoGreen = true
	for _, v := range []struct {
		verb string
		in   map[string]any
	}{{"branch_open", map[string]any{"card": card}}, {"mr_open", map[string]any{"card": card, "title": "x"}}} {
		if _, err := call(v.verb, v.in); err != nil {
			t.Fatalf("%s: %v", v.verb, err)
		}
	}
	return map[string]any{"card": card, "sha": f.branches["card/"+card]}
}

func TestForgejoMergeDeletesTheMergedBranch(t *testing.T) {
	f := newFakeForgejo(t)
	card := forgejoMerged(t, f, "P1-9")
	_, call := f.runner(t)
	m, err := call("merge", card)
	if err != nil || m["result"] != Merged {
		t.Fatalf("merge: %v %v", m, err)
	}
	if _, there := f.branches["card/P1-9"]; there {
		t.Fatalf("the merged branch card/P1-9 is still there: %v", f.branches)
	}
	if m["branch_deleted"] != true {
		t.Errorf("the answer does not say the branch is gone: %v", m)
	}
	if _, there := f.branches["main"]; !there {
		t.Fatal("the base branch is gone")
	}
	if f.called("DELETE") {
		t.Errorf("the connector deleted by hand: the merge's own field does it: %v", f.calls)
	}
}

func TestForgejoMergeKeepsABranchAnotherOpenRequestUses(t *testing.T) {
	f := newFakeForgejo(t)
	card := forgejoMerged(t, f, "P1-9")
	f.prs = append(f.prs, &fakePR{number: 2, head: "card/P1-9", sha: f.branches["card/P1-9"]}) // a second open request on the same head
	_, call := f.runner(t)
	if m, err := call("merge", card); err != nil || m["result"] != Merged {
		t.Fatalf("merge: %v %v", m, err)
	}
	if _, there := f.branches["card/P1-9"]; !there {
		t.Fatal("a branch with an open request was deleted")
	}
	if f.merges[0]["delete_branch_after_merge"] != false && f.merges[0]["delete_branch_after_merge"] != nil {
		t.Errorf("the merge asked for the delete although the branch is in use: %v", f.merges[0])
	}
}

// An owner's merge in Forgejo (or a merge asked twice) leaves the request merged and the branch behind: the next merge call removes it.
func TestForgejoRemovesTheBranchOfAnAlreadyMergedRequest(t *testing.T) {
	f := newFakeForgejo(t)
	card := forgejoMerged(t, f, "P1-9")
	f.prs[0].merged = true // merged by the owner, in Forgejo, with the branch kept
	_, call := f.runner(t)
	m, err := call("merge", card)
	if err != nil || m["already"] != true {
		t.Fatalf("merge: %v %v", m, err)
	}
	if _, there := f.branches["card/P1-9"]; there {
		t.Fatal("the branch of a merged request is still there")
	}
}

func githubMerged(t *testing.T, f *fakeGitHub, card string) map[string]any {
	t.Helper()
	f.autoGreen = true
	for _, v := range []struct {
		verb string
		in   map[string]any
	}{{"branch_open", map[string]any{"card": card}}, {"mr_open", map[string]any{"card": card, "title": "x"}}} {
		if _, err := f.call(t, v.verb, "tok-fine", v.in, f.cfg()); err != nil {
			t.Fatalf("%s: %v", v.verb, err)
		}
	}
	return map[string]any{"card": card, "sha": f.branches["card/"+card]}
}

func TestGitHubMergeDeletesTheMergedBranch(t *testing.T) {
	f := newFakeGitHub(t)
	card := githubMerged(t, f, "P1-9")
	m, err := f.call(t, "merge", "tok-fine", card, f.cfg())
	if err != nil || m["result"] != Merged {
		t.Fatalf("merge: %v %v", m, err)
	}
	if _, there := f.branches["card/P1-9"]; there {
		t.Fatalf("the merged branch is still there: %v", f.branches)
	}
	if _, there := f.branches["main"]; !there || m["branch_deleted"] != true {
		t.Errorf("base %v, answer %v", f.branches, m)
	}
}

func TestGitHubMergeKeepsABranchAnotherOpenRequestUses(t *testing.T) {
	f := newFakeGitHub(t)
	card := githubMerged(t, f, "P1-9")
	f.prs = append(f.prs, &fakePR{number: 2, head: "card/P1-9", sha: f.branches["card/P1-9"]})
	if m, err := f.call(t, "merge", "tok-fine", card, f.cfg()); err != nil || m["result"] != Merged {
		t.Fatalf("merge: %v %v", m, err)
	}
	if _, there := f.branches["card/P1-9"]; !there {
		t.Fatal("a branch with an open request was deleted")
	}
}

func TestGitHubRemovesTheBranchOfAnAlreadyMergedRequest(t *testing.T) {
	f := newFakeGitHub(t)
	card := githubMerged(t, f, "P1-9")
	f.prs[0].merged = true
	m, err := f.call(t, "merge", "tok-fine", card, f.cfg())
	if err != nil || m["already"] != true {
		t.Fatalf("merge: %v %v", m, err)
	}
	if _, there := f.branches["card/P1-9"]; there {
		t.Fatal("the branch of a merged request is still there")
	}
}

// An owner's merge leaves the branch; commits pushed to it afterwards are new work, not the merged head: the branch stays.
func TestForgejoKeepsAMergedBranchThatMovedOn(t *testing.T) {
	f := newFakeForgejo(t)
	card := forgejoMerged(t, f, "P1-9")
	f.prs[0].merged = true
	f.push("card/P1-9", "c-new")
	_, call := f.runner(t)
	if m, err := call("merge", card); err != nil || m["already"] != true || m["branch_deleted"] != false {
		t.Fatalf("merge: %v %v", m, err)
	}
	if f.branches["card/P1-9"] != "c-new" {
		t.Fatalf("commits pushed after the merge were deleted: %v", f.branches)
	}
}

func TestGitHubKeepsAMergedBranchThatMovedOn(t *testing.T) {
	f := newFakeGitHub(t)
	card := githubMerged(t, f, "P1-9")
	f.prs[0].merged = true
	f.pushTo("card/P1-9", "c-new")
	if m, err := f.call(t, "merge", "tok-fine", card, f.cfg()); err != nil || m["already"] != true || m["branch_deleted"] != false {
		t.Fatalf("merge: %v %v", m, err)
	}
	if f.branches["card/P1-9"] != "c-new" {
		t.Fatalf("commits pushed after the merge were deleted: %v", f.branches)
	}
}

// Deleting the branch is best effort: a listing that fails keeps the branch and never fails the merge, on a merge and on an already merged request.
func TestAFailedListingNeverFailsTheMerge(t *testing.T) {
	f := newFakeForgejo(t)
	card := forgejoMerged(t, f, "P1-9")
	f.pullsFail = f.pullsSeen + 2 // the request is found (one listing); the check for other requests fails
	_, call := f.runner(t)
	m, err := call("merge", card)
	if err != nil || m["result"] != Merged || m["branch_deleted"] != false {
		t.Fatalf("forgejo merge: %v %v", m, err)
	}
	f.prs[0].merged = true
	f.pullsFail, f.pullsSeen = 0, 0
	f.branches["card/P1-9"] = "m0"
	f.pullsFail = 2
	if m, err := call("merge", card); err != nil || m["already"] != true {
		t.Fatalf("forgejo already merged: %v %v", m, err)
	}

	g := newFakeGitHub(t)
	gcard := githubMerged(t, g, "P1-9")
	g.pullsFail = g.pullsSeen + 2
	gm, err := g.call(t, "merge", "tok-fine", gcard, g.cfg())
	if err != nil || gm["result"] != Merged || gm["branch_deleted"] != false {
		t.Fatalf("github merge: %v %v", gm, err)
	}
	if _, there := g.branches["card/P1-9"]; !there {
		t.Error("github: the branch was deleted although the check could not be made")
	}
}
