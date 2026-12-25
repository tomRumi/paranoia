package environment

import (
	"net/url"
	"sort"
	"strconv"
	"strings"

	"agent_orchestrator/pkg/domain/environment"
	envsvc "agent_orchestrator/pkg/service/environment"
)

// The form's field names: one per section's field, a tick per id (sec_use_<id>, mcp_use_<id>), a select per slot (slot_<slot>) and one value per picked skill (skill).
const (
	fileUse, fileName, fileRO = "sec_use_", "sec_file_", "sec_ro_"
	extraUse, slotField       = "mcp_use_", "slot_"
)

// inputOf reads the posted form as the service's Input.
func inputOf(f url.Values) envsvc.Input {
	get := func(k string) string { return strings.TrimSpace(f.Get(k)) }
	in := envsvc.Input{Note: get("note"), Egress: f.Get("egress"), Image: get("image_ref"), Browser: get("browser") != "", Dangerous: get("allow_dangerous") != "",
		Limits: environment.Limits{Memory: get("memory")}, Slots: map[string]string{}, Skills: []string{}, Extra: []int64{}, Files: []environment.FileUse{}}
	in.Base, _ = strconv.Atoi(get("base_version"))
	in.Limits.CPUs, _ = strconv.ParseFloat(get("cpus"), 64)
	in.Limits.Pids, _ = strconv.Atoi(get("pids"))
	in.Limits.StateMB, _ = strconv.Atoi(get("state_max_mb"))
	in.CacheFolders, in.CacheCommand = f.Get("cache_folders"), get("cache_command")
	for k := range f {
		switch {
		case strings.HasPrefix(k, fileUse):
			if id, err := strconv.ParseInt(strings.TrimPrefix(k, fileUse), 10, 64); err == nil {
				n := strconv.FormatInt(id, 10)
				in.Files = append(in.Files, environment.FileUse{Secret: id, File: get(fileName + n), InRO: get(fileRO+n) != ""})
			}
		case strings.HasPrefix(k, extraUse):
			if id, err := strconv.ParseInt(strings.TrimPrefix(k, extraUse), 10, 64); err == nil {
				in.Extra = append(in.Extra, id)
			}
		case strings.HasPrefix(k, slotField):
			in.Slots[strings.TrimPrefix(k, slotField)] = get(k)
		}
	}
	for _, k := range f["skill"] {
		if k = strings.TrimSpace(k); k != "" {
			in.Skills = append(in.Skills, k)
		}
	}
	sort.Slice(in.Files, func(i, j int) bool { return in.Files[i].Secret < in.Files[j].Secret })
	sort.Slice(in.Extra, func(i, j int) bool { return in.Extra[i] < in.Extra[j] })
	sort.Strings(in.Skills)
	return in
}

func egressText(f envsvc.Form) string { return environment.EgressText(f.Env.Egress) }

// keepTyped puts what was posted back into the form after a refusal, so the owner fixes one field instead of typing all again; the version and the image stay the stored ones.
func keepTyped(f *envsvc.Form, v url.Values) {
	in := inputOf(v)
	f.Env.Limits, f.Env.Browser, f.Env.Dangerous, f.Env.Note = in.Limits, in.Browser, in.Dangerous, in.Note
	f.Env.CacheFolders, f.Env.CacheCommand = strings.Split(strings.ReplaceAll(in.CacheFolders, "\r\n", "\n"), "\n"), in.CacheCommand
	for i := range f.Files {
		f.Files[i].Selected = false
		for _, u := range in.Files {
			if u.Secret == f.Files[i].ID {
				f.Files[i].Selected, f.Files[i].File, f.Files[i].InRO = true, u.File, u.InRO
			}
		}
	}
	for i := range f.Extra {
		f.Extra[i].Selected = false
		for _, id := range in.Extra {
			f.Extra[i].Selected = f.Extra[i].Selected || id == f.Extra[i].ID
		}
	}
	for i := range f.Slots {
		f.Slots[i].Answer = in.Slots[f.Slots[i].Slot]
		for j := range f.Slots[i].Choices {
			f.Slots[i].Choices[j].Selected = f.Slots[i].Choices[j].Name == f.Slots[i].Answer
		}
	}
	for i := range f.Skills {
		f.Skills[i].Selected = false
		for _, k := range in.Skills {
			f.Skills[i].Selected = f.Skills[i].Selected || k == f.Skills[i].Name
		}
	}
}
