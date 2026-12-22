package imagebuild

import (
	"strings"
	"testing"
)

const d64 = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

var (
	baseDeb  = "docker.io/library/debian@sha256:" + d64
	baseNode = "docker.io/library/node@sha256:" + d64
)

// The declared bases are the fence's input: only a registry image named by digest passes. Transports, localhost (another project's image on the box), bare names that podman
// would resolve through its search list, tags, and a registry on the never list are refused.
func TestOnlyRegistryImagesByDigestAreBases(t *testing.T) {
	if err := CheckBases([]string{baseDeb, "registry.example.net:5000/team/tool@sha256:" + d64}, nil); err != nil {
		t.Fatal(err)
	}
	for name, b := range map[string]string{
		"oci-archive":    "oci-archive:/srv/x.tar",
		"oci-archive@":   "oci-archive:/srv/x.tar@sha256:" + d64,
		"dir":            "dir:/srv/img",
		"docker-archive": "docker-archive:/tmp/x.tar",
		"docker://":      "docker://docker.io/library/alpine@sha256:" + d64,
		"containers-st":  "containers-storage:localhost/ao-project-other:3",
		"localhost":      "localhost/ao-project-other@sha256:" + d64,
		"localhost port": "localhost:5000/x@sha256:" + d64,
		"bare name":      "alpine@sha256:" + d64,
		"tag":            "docker.io/library/alpine:3",
		"tag and digest": "docker.io/library/alpine:3@sha256:" + d64,
		"short digest":   "docker.io/library/alpine@sha256:abc",
		"upper case":     "Docker.io/library/alpine@sha256:" + d64,
	} {
		if err := CheckBases([]string{b}, nil); err == nil {
			t.Errorf("%s: %q passed", name, b)
		}
	}
	if err := CheckBases(nil, nil); err == nil {
		t.Error("no bases passed")
	}
	if err := CheckBases([]string{"site.example.com/x/y@sha256:" + d64}, []string{"SITE.example.com"}); err == nil || !strings.Contains(err.Error(), "on no list") {
		t.Errorf("never registry: %v", err)
	}
}

func TestARecipeOnItsDeclaredBasesPassesThePreCheck(t *testing.T) {
	ok := `# the project's image
FROM ` + baseDeb + ` AS base
ARG SNAP=1
COPY --from=` + baseNode + ` /usr/local /usr/local
RUN apt-get update \
 && apt-get install -y git
FROM base
COPY --from=base /etc/os-release /x
COPY --from=0 /etc/hostname /y
LABEL ao.browser="true"
USER 2001`
	if err := CheckContainerfile(ok, []string{baseDeb, baseNode}); err != nil {
		t.Fatal(err)
	}
}

// The pre-check gives early words; it is not the boundary (the build sees only the declared bases), so these cases are about the words, not about the fence.
func TestThePreCheckNamesWhatTheBuildWillNotHave(t *testing.T) {
	bases := []string{baseDeb}
	for name, c := range map[string]struct{ file, want string }{
		"undeclared":    {"FROM debian:12", "line 1: FROM debian:12 is not one of the declared base images"},
		"other digest":  {"FROM docker.io/library/alpine@sha256:" + d64, "line 1"},
		"copy from":     {"FROM " + baseDeb + "\nCOPY --from=node:22 /a /b", "line 2: COPY --from=node:22"},
		"add":           {"FROM " + baseDeb + "\nADD https://example.com/x.tgz /x", "line 2: ADD"},
		"run flag":      {"FROM " + baseDeb + "\nRUN --network=host wget x", "line 2: RUN --network=host"},
		"no from":       {"RUN true", "no FROM"},
		"continued":     {"FROM " + baseDeb + "\nRUN true \\\n && true\nFROM \\\n  debian:12", "line 4"},
		"from flag":     {"FROM --platform=x " + baseDeb, "line 1"},
		"only comments": {"  \n# only a comment\n", "no FROM"},
	} {
		err := CheckContainerfile(c.file, bases)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want %q", name, err, c.want)
		}
	}
}

// The hosts the owner types: one rule for spaces, commas, case and a trailing dot, duplicates once.
func TestBuildHostsAreParsedOnce(t *testing.T) {
	got := ParseHosts(" Snapshot.Debian.org, registry.npmjs.org.\nsnapshot.debian.org  \n\n")
	if strings.Join(got, " ") != "snapshot.debian.org registry.npmjs.org" {
		t.Fatalf("%q", got)
	}
}

// A recipe cannot name the open-egress entry as a build host: the entry belongs to an attended run's list alone (launcher.CheckHosts refuses it for every caller).
func TestARecipeWithAStarHostIsRefused(t *testing.T) {
	rc := Recipe{File: "FROM " + baseDeb + "\n", Bases: []string{baseDeb}, Hosts: []string{"registry.example", "*"}}
	if _, err := rc.check(nil); err == nil || !strings.Contains(err.Error(), "not a host name") {
		t.Errorf("a recipe with * passed: %v", err)
	}
}
