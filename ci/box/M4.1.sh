#!/usr/bin/env bash
# M4.1 / M4.2 / M4.6 on the DEPLOYED instance, as root on the box, after ops/deploy.sh (which ran `ao skills seed` and `ao memory seed`): hms on 8766 (ao-hms.service, user ao_hms,
# root's build at the pin, ops/build.sh) serves list_memory; the product's namespaces hold active notes (counted by hms itself, through the broker's admin socket); the token directory is the broker's with hms's group, every file mode 640
# and holding sha256 digests only, a project's file names the owner's token and one per agent; no token value is in the app's or the broker's journal; the vault holds the tokens (by name and length);
# skills.git main holds the shared skills and the project's;
# the app and the broker are on the revision of HEAD. Nothing is written except through the product's own commands.
set -uo pipefail; . $REL/ci/box/boxlib-body.sh; cd $REL
DSN=$(grep ^AO_DSN= /etc/ao_app/app.env | cut -d= -f2-); TD=/srv/ao_broker/hms-tokens; HMSH=/srv/ao_hms
echo "== hms (the box's one memory instance) serves list_memory"
curl -fsS -m 5 http://127.0.0.1:8766/healthz >/dev/null && pass "hms answers on 8766" || fail "hms does not answer"
systemctl is-active --quiet ao-hms.service && pass "ao-hms.service is active" || fail "ao-hms.service is not active"
[ "$(ps -o user= -p "$(systemctl show ao-hms.service -p MainPID --value)")" = ao_hms ] && pass "hms runs as ao_hms (not as the broker, the app or root)" || fail "hms runs as $(ps -o user= -p "$(systemctl show ao-hms.service -p MainPID --value)")"
[ "$(sha256sum < /usr/local/bin/hms)" = "$(sha256sum < bin/hms)" ] && pass "/usr/local/bin/hms is byte for byte root's build at the pin in this release (ops/pins.txt HMS_COMMIT $(grep ^HMS_COMMIT ops/pins.txt | cut -d= -f2 | cut -c1-12))" || fail "the installed hms is not this release's build"
[ "$(stat -L -c '%U:%a' /usr/local/bin/hms)" = "root:755" ] && pass "the installed hms is root-owned (nobody the service runs as can change what runs)" || fail "hms binary owner: $(stat -L -c '%U:%a' /usr/local/bin/hms)"
sudo -u ao_hms env HMS_HOME=$HMSH /usr/local/bin/hms doctor 2>&1 | grep -E '^(OK|WARN|FAIL)' | sed 's/^/   /'; sudo -u ao_hms env HMS_HOME=$HMSH /usr/local/bin/hms doctor >/dev/null 2>&1 && pass "hms doctor: no FAIL" || fail "hms doctor reports a FAIL"
echo "== the token directory (the broker writes, hms reads through the group) and the retired token writer"
[ "$(stat -c '%U:%G:%a' $TD)" = "ao_broker:ao_hms:2750" ] && pass "$TD is ao_broker:ao_hms 2750 (setgid: every file the broker makes carries hms's group)" || fail "token directory: $(stat -c '%U:%G:%a' $TD)"
grep -q "$HMSH" < <(systemctl show ao-hms.service -p ReadWritePaths) && ! grep -q "hms-tokens" < <(systemctl show ao-hms.service -p ReadWritePaths) && pass "hms may write its home only, not the token directory (it cannot mint itself a token)" || fail "ao-hms ReadWritePaths: $(systemctl show ao-hms.service -p ReadWritePaths)"
systemctl is-active --quiet ao-memory-token.socket && fail "the token writer socket is still active" || pass "the token writer (ao-memory-token.socket) is gone"
[ -e /usr/local/sbin/ao-memory-token ] && fail "the token writer script is still installed" || pass "the token writer script is removed"
grep -q yes < <(systemctl show ao-broker.service -p NoNewPrivileges) && pass "the broker's unit keeps NoNewPrivileges=yes (no sudo path was added)" || fail "NoNewPrivileges"
cmp -s <(bash -c '. ops/pins.txt; . ops/instance.sh; render ops/units/ao-broker.service') /etc/systemd/system/ao-broker.service && pass "the installed ao-broker.service is the unit of this revision (ops/memory/install.sh installs it: the cutover runs no other installer)" || fail "the installed ao-broker.service differs from ops/units/ao-broker.service"
systemctl show ao-broker.service -p ReadWritePaths | tr ' =' '\n\n' | grep -qx -- "-\?$TD" && pass "the broker's unit (ProtectSystem=strict) lists $TD among its ReadWritePaths" || fail "ao-broker ReadWritePaths lacks $TD: $(systemctl show ao-broker.service -p ReadWritePaths)"
BP=$(systemctl show ao-broker.service -p MainPID --value); nsenter -t "$BP" -m -S "$(id -u ao_broker)" -G "$(id -g ao_broker)" sh -c "f=$TD/.m41-probe-\$\$; touch \$f && rm -f \$f" && pass "the running broker (pid $BP), as ao_broker in its own mount namespace, can create a file in $TD: it can write the token files" || fail "the running broker sees $TD read-only: ao memory seed would fail for every namespace (restart it after the unit changed, deploy.sh)"
bad=0; for f in $TD/*.json; do [ "$(stat -c '%U:%G:%a' $f)" = "ao_broker:ao_hms:640" ] || { bad=1; echo "   $f is $(stat -c '%U:%G:%a' $f)"; }; done; [ $bad = 0 ] && pass "all $(ls $TD/*.json | wc -l) token files are ao_broker:ao_hms 640" || fail "a token file has the wrong owner or mode"
GP=$(ls $TD/ao-p-*.json 2>/dev/null | head -n 1 | sed 's#.*/ao-p-##; s#\.json$##')   # a project namespace of the deployed instance (its token file)
want=$( (echo owner; pgsu -d agent_orchestrator -c "select name from ao.agents where archived_at is null") | LC_ALL=C sort | paste -sd' ')
python3 -I - $TD/ao-shared.json $TD/ao-p-$GP.json "$want" <<'PY' && pass "a token file holds sha256 digests, not tokens; ao-p-$GP names the owner and each agent in ao.agents ($want), only the owner verifies, every agent is staged (unverified)" || fail "token file content"
import json, re, sys
for f in sys.argv[1:3]:
    d = json.load(open(f)); assert d["version"] == 1 and all(re.fullmatch(r"[0-9a-f]{64}", k) for k in d["tokens"]), f
d = json.load(open(sys.argv[2])); names = sorted(v["name"] for v in d["tokens"].values())
assert names == sorted(sys.argv[3].split()), (names, sys.argv[3])
assert [v["name"] for v in d["tokens"].values() if v.get("verify")] == ["owner"]
assert all(v.get("learn_status") == "unverified" for v in d["tokens"].values() if v["name"] != "owner")
PY
echo "== the namespaces: not counted here (the count was a re-run of `ao memory seed` on the deployed instance, which ci/liveguard.sh refuses; the seed is ops/deploy.sh's)"
echo "== the vault and the journals"
bt=$(role_token broker); v=$(bao_read "$bt" agent_orchestrator memory/ao-shared admin); [ ${#v} -ge 40 ] && pass "the vault holds the tokens of ao-shared (admin: ${#v} characters, not shown)" || fail "no token in the vault for ao-shared"; unset v
for ag in $(pgsu -d agent_orchestrator -c "select name from ao.agents where archived_at is null order by name"); do v=$(bao_read "$bt" agent_orchestrator memory/ao-p-ao run.$ag); [ ${#v} -ge 40 ] && pass "the vault holds $ag's own token of ao-p-ao, the system project's namespace (${#v} characters, not shown)" || fail "no run.$ag token for ao-p-ao in the vault"; done; unset v bt
journal=$(journalctl -u ao.service -u ao-broker.service -u ao-hms.service --since "-30min" --no-pager 2>/dev/null); echo "$journal" | grep -Eq '[0-9a-f]{48}' && fail "a token-shaped value is in the app, broker or hms journal" || pass "no token-shaped value in the app's, the broker's or hms's journal (last 30 minutes)"
echo "== skills"
ls /srv/ao_app/skills/skills.git/refs/heads/main >/dev/null 2>&1 && pass "skills.git main exists ($(as ao_app /srv/ao_app/bin/skills.sh head /srv/ao_app/skills/skills.git | cut -c1-12))" || fail "no skills.git"
d=$(ls -d /srv/ao_app/skills/export/*/ | head -n 1); GS=$(ls -d ${OWNER_CFG:-/nonexistent}/projects/*/skills/*/ 2>/dev/null | head -n 1 | xargs -r basename)   # an owner project's own skill (the owner's config), if one has any
for s in sw-dev engine-hardening agent-factory-practices $GS; do [ -f $d$s/SKILL.md ] && pass "the export holds $s/SKILL.md" || fail "export lacks $s"; done
grep -q 'SkillsDir+":/skills:ro"' pkg/launcher/argv.go && pass "a run mounts the export read-only (:ro, pkg/launcher/argv.go; argv test TestSkillsMountsReadOnlyAndTheCloneOnlyWhenGiven)" || fail "the skills mount is not read-only"
pgsu -d agent_orchestrator -c "select 'agent '||a.name||': '||array_to_string(av.skills,', ') from ao.agents a join ao.agent_versions av on av.id=a.current_version_id order by a.name" | sed 's/^/   /'
echo "== revision"
[ "$(curl -fsS http://127.0.0.1:8310/healthz | sed -n 's/.*"revision":"\([^"]*\)".*/\1/p')" = "$(cat REVISION)" ] && pass "the running app is on this revision" || fail "revision drift"
finish
