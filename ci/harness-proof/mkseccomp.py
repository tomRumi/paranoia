#!/usr/bin/env python3
"""mkseccomp.py <out.json> <syscall>...  : podman's default seccomp profile with the named syscalls allowed without a capability.
Default rule 17/18 allow chroot only with CAP_SYS_CHROOT; here the ERRNO rule for those names is dropped and an unconditional ALLOW is added."""
import json, sys
names = set(sys.argv[2:])
d = json.load(open("/usr/share/containers/seccomp.json"))
keep = []
for s in d["syscalls"]:
    if s["action"] == "SCMP_ACT_ERRNO" and set(s["names"]) <= names:
        continue                                  # whole rule is only about our names: drop it
    if s["action"] == "SCMP_ACT_ERRNO" and set(s["names"]) & names:
        s["names"] = [n for n in s["names"] if n not in names]
    keep.append(s)
keep.append({"names": sorted(names), "action": "SCMP_ACT_ALLOW", "args": [], "comment": "S8: chromium namespace sandbox"})
d["syscalls"] = keep
json.dump(d, open(sys.argv[1], "w"))
