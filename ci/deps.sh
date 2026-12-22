#!/usr/bin/env bash
# Fail on any module not in ci/allowed-deps.txt, and on a direct import of a module not marked direct there.
# Format of ci/allowed-deps.txt: "<module> direct|indirect" per line.
set -euo pipefail
cd "$(dirname "$0")/.."; export PATH=/usr/local/lib/paranoia/go/bin:$PATH GOPATH=${GOPATH:-/srv/ao_ci/gopath} GOFLAGS=-mod=vendor GOPROXY=off
allowed=ci/allowed-deps.txt; fail=0
# 1. every module in the vendor tree is listed
if [ -f vendor/modules.txt ]; then
  awk '/^# /{print $2}' vendor/modules.txt | sort -u | while read -r m; do
    grep -q "^$m " "$allowed" || { echo "deps: module $m is vendored but not in $allowed"; exit 1; }
  done || fail=1
fi
# 2. every compiled module is listed; modules imported by our own code are marked direct
go list -deps -f '{{.ImportPath}}|{{if .Module}}{{.Module.Path}}{{end}}|{{if .Module}}{{.Module.Main}}{{end}}|{{join .Imports " "}}' ./... 2>/dev/null | awk -F'|' -v allowed="$allowed" '
  BEGIN{ while((getline l < allowed)>0){ split(l,a," "); kind[a[1]]=a[2] } }
  { mod[$1]=$2; main[$1]=$3; imps[$1]=$4 }
  END{ bad=0
    for(p in mod){ m=mod[p]; if(m==""||main[p]=="true") continue
      if(!(m in kind)){ print "deps: module " m " (package " p ") is not in " allowed; bad=1 } }
    for(p in mod){ if(main[p]!="true") continue; n=split(imps[p],ii," ")
      for(i=1;i<=n;i++){ q=ii[i]; m=mod[q]; if(m==""||main[q]=="true") continue
        if(kind[m]!="direct"){ print "deps: " p " imports " q " but module " m " is not marked direct in " allowed; bad=1 } } }
    exit bad }' || fail=1
[ $fail = 0 ] || exit 1
echo "deps ok"
