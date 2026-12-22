package seed

import "path/filepath"

// Options say where the harness lives on this box and whether its contract test has passed.
type Options struct {
	HarnessDir string // directory of the harness tree (hashed into harness_versions)
	ContractOK bool   // set contract_ok_at (tests; production sets it after ci/harness-contract passes)
	// NeverHostsFile is a file the owner holds OUTSIDE the repository, one host per line (# starts a comment): the real site's names, which the code must not contain. Every seed adds them to the
	// setting egress_never_hosts. Empty: no file is read. A file that is named and cannot be read stops the seed.
	NeverHostsFile string
	// ProjectsDir is an extra directory of fixture projects (<dir>/<slug>/project.json), seeded besides <root>/projects. Tests and CI only: the product seed holds templates and defaults, and
	// production's `ao seed` never sets it.
	ProjectsDir string
}

// projectFiles lists the project.json files to seed: the product's <root>/projects/*, then the fixtures' <extra>/* when extra is set.
func projectFiles(root, extra string) []string {
	files, _ := filepath.Glob(filepath.Join(root, "projects", "*", "project.json"))
	if extra != "" {
		more, _ := filepath.Glob(filepath.Join(extra, "*", "project.json"))
		files = append(files, more...)
	}
	return files
}
