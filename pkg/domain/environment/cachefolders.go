package environment

import (
	"path"
	"strings"
)

// CacheFolders reads the build-cache folders of the form (one per line) and says in words why they cannot be saved. Each is a clean path below /state that a mount flag can carry.
func CacheFolders(text string) (folders []string, problem string) {
	for _, line := range strings.Split(text, "\n") {
		f := strings.TrimSpace(line)
		if f == "" {
			continue
		}
		if why := badCacheFolder(f); why != "" {
			return nil, "The build-cache folder " + f + " cannot be used: " + why + "."
		}
		for _, o := range folders {
			if o == f || strings.HasPrefix(o, f+"/") || strings.HasPrefix(f, o+"/") {
				return nil, "The build-cache folders " + o + " and " + f + " lie inside one another. Name each folder once, none inside another."
			}
		}
		folders = append(folders, f)
	}
	return folders, ""
}

func badCacheFolder(f string) string {
	switch {
	case strings.ContainsAny(f, ":,\x00"):
		return "a folder name cannot hold : or ,"
	case strings.Contains(f, ".."):
		return "a folder name cannot hold .."
	case path.Clean(f) != f:
		return "write it as a plain path, such as /state/name"
	case !strings.HasPrefix(f, "/state/"):
		return "it must lie below /state"
	case f == "/state/home":
		return "/state/home is the agent's home, not a cache"
	}
	for _, own := range []string{"/state/home/.claude", "/state/pi"} { // the harnesses' sessions and memory: a mount would empty them
		if f == own || strings.HasPrefix(f, own+"/") {
			return own + " holds the agent's own files, not a cache"
		}
	}
	return ""
}

// CacheSetting says why the pair of folders and fill command cannot be saved: each needs the other.
func CacheSetting(folders []string, command string) string {
	switch {
	case len(folders) > 0 && command == "":
		return "Build caches: the folders are named but the fill command is empty. Give both, or neither."
	case len(folders) == 0 && command != "":
		return "Build caches: the fill command is given but no folder is named. Give both, or neither."
	}
	return ""
}
