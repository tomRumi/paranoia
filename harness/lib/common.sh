#!/bin/bash
# harness/lib/common.sh: what Pi's and the Claude CLI's glue share (design 8.1, 8.2, 8.4). ops/harness-stage.sh installs it as lib.sh next to each harness's `run`, so a harness tree
# is self-contained and the tree hash covers it. Sourced, never run. Needs bash, jq, curl-free (bash /dev/tcp), coreutils (timeout, date -d, mktemp, tee).
#   rj EXPR            a value of /config/role.json ('' for null)
#   wake_prompt ARG    the prompt of a wake from its inbox/msg.json (ARG): the owner's message as typed in a chat turn (kind chat), else the card line and the text
#   emit KIND TEXT     one line of our own in /outbox/events.jsonl
#   start_fwd          sockfwd to the broker's socket, when there is one
#   ready_verb JSON    the `ready` verb: our own problems (a JSON array) plus the broker's /ready, the work directory's mode and a CONNECT through the proxy
#   session_check VERB   (needs own_session from the harness) sets SESSION_NOTE when a `deliver` finds no conversation of this harness; note_session writes /state/session after the fact
#   redact_filter      stdin to stdout, every line with the run's secret values replaced by [redacted] (finding 2 of the slice-3 review)
#   redact_stored      the same, in place, for the files a run leaves (its outbox and the harness's own session files)
#   ask_with PROMPT    how the prompt reaches the agent program: as an argument, or on stdin when it is long
#   run_streamed ...   an agent process whose stdout is kept raw and translated into events.jsonl WHILE it runs
#   supervise ...      waits for it; stops it at the turn cap only when the role sets one (max_turns; none by default, 13 Nov)
#   exit_class TEXT    the one table from an error text to an exit code (design 8.2)
#   answer_text        stdin: the main conversation's blocks in order; stdout: the answer of the turn file, every text of them
#   limits_watch       /outbox/limits.json when this shell ends: what the container's own counters say (PAR-231)
#   skill_dirs         the skills the launcher mounted, one /skills/<name> per line (each a folder with a SKILL.md)
#   received_write SOURCE SKILLS TOOLS [REPO]   /outbox/received.json (design v3 M4 §6.3), names only: the skills and tools as the harness says (JSON arrays), plus the files under /run/secrets
#                      and which credential variables are set (SECRET_NAMES: the known ones and the launcher's FACTORY_SECRET_ENV)
ROLE=/config/role.json
rj() { jq -r "$1 // empty" "$ROLE" 2>/dev/null; }
# wake_prompt ARG: what the agent is told, from the wake's inbox/msg.json. msg.json "kind" is the run's own ao.runs.kind (pkg/render): in a chat turn the text is the owner's message and
# nothing else goes in front of it, as if they had typed it into the CLI. Every other kind (a card run, a deputy check, or no kind) keeps the card line before the text.
wake_prompt() {
  if [ "$(jq -r '.kind // empty' "$1")" = chat ]; then jq -r .text "$1"; return; fi
  printf 'Card %s in project %s, status %s.\n%s\n' "$(jq -r .card "$1")" "$(jq -r .project "$1")" "$(jq -r .status "$1")" "$(jq -r .text "$1")"
}
# subagent_model_env VAR DEFAULT: the Claude CLI reads its subagents' model from CLAUDE_CODE_SUBAGENT_MODEL (claude 2.1.284 binary: `e=process.env.CLAUDE_CODE_SUBAGENT_MODEL; e&&e!=="inherit"?e:"inherit"`).
# Set it from role.json subagent_model, else to DEFAULT (the run's own model: subagents are pinned to it, never to whatever the CLI would pick or the outside environment holds).
subagent_model_env() { local m; m="$(rj .subagent_model)"; export "$1=${m:-$2}"; }
emit() { jq -nc --arg k "$1" --arg t "$2" '{t:now,kind:$k,text:$t}' >> /outbox/events.jsonl 2>/dev/null; }
# autoload_line FILE... : the one start line (kind sys) that names the instruction files the agent program loads by itself, of the candidates given in its own load order: each that is
# there, with its size ("harness auto-load: /work/CLAUDE.md (812 bytes); ..." or "harness auto-load: none"). The run page lists them (web/screens/runs contextSources reads this form).
autoload_line() {
  local f out=
  for f in "$@"; do [ -f "$f" ] && out="${out:+$out; }$f ($(wc -c < "$f" | tr -d ' ') bytes)"; done
  emit sys "harness auto-load: ${out:-none}"
}

# --- the conversation (slice-3 review, finding 1). Whether THIS harness holds the card's conversation is its own question, answered from its own files (own_session, defined by each harness's
# `run`): the marker /state/session is only a note made afterwards, by note_session, that a conversation was saved. It was written before the harness had saved anything, and both harnesses
# share it, so a card moved from Pi to the CLI, or a run killed in its first half second, left a marker for a conversation that was not there; the next `deliver` resumed it and failed.
# Now a conversation is resumed exactly when this harness holds it. A `deliver` that finds none starts a new one and SAYS SO: the words go to the log and into result.json (session_note),
# which the engine puts on the card. The new conversation is given what any run is given: the card's history (/inbox/history.md) and the work directory.
SESSION_NOTE=
session_check() { # VERB
  [ "$1" = deliver ] && ! own_session && SESSION_NOTE="The earlier conversation of this card is not in this harness (another harness kept it, or it was never saved), so this run started a new one. It was given the card's history and the work directory; what was said before is not in its memory."
  [ -z "$SESSION_NOTE" ] || emit log "$SESSION_NOTE"
  return 0
}
note_session() { if own_session; then printf '%s\n' "$sid" > /state/session; else rm -f /state/session; fi; }

# --- secrets: what a run was given never reaches a stored file (slice-3 review, finding 2: an agent that prints its environment put the provider key and the Max token in its transcript).
# By VALUE, not by pattern: the values are in this process's environment, under the names of the credentials this glue knows and any the launcher lists in FACTORY_SECRET_ENV (names, comma
# separated; pkg/launcher). A value is also removed in the form JSON writes it inside a string. A value under 8 characters is a setting (a dummy), not a secret. The same rule is
# pkg/redact in Go, which the app and the scrub use; this is the container's copy because the two share no runtime.
_fse="${FACTORY_SECRET_ENV:-}"; SECRET_NAMES="PROVIDER_API_KEY CLAUDE_CODE_OAUTH_TOKEN ANTHROPIC_API_KEY ANTHROPIC_AUTH_TOKEN ${_fse//,/ }"
# The env's tool credentials are values the run holds too: the files under /run/secrets (pkg/launcher secretfiles.go; a name starts with a letter or digit, pkg/domain/environment SecretFileName, so
# the glob sees every one). FACTORY_SECRETS_DIR moves it for the test (pkg/redact harness_test.go). Each value is removed in the forms of pkg/redact Forms: as it is, without a final newline,
# each line of a multi-line value (this filter reads line by line: a whole PEM key is never in one line), and each of those as JSON writes it in a string (also with Go's \u0026 for < > &), percent-encoded (@uri, with the
# characters jq 1.6 left alone encoded too) and in base64 as it reads at a 3-byte boundary (full groups only). A value at another offset of a base64 text is not found.
SECRETS_DIR="${FACTORY_SECRETS_DIR:-/run/secrets}"
redact_filter() {
  local f; local -a sf=()
  for f in "$SECRETS_DIR"/*; do [ -f "$f" ] && [ -r "$f" ] && sf+=(--rawfile "sf_${#sf[@]}" "$f"); done
  jq -nR --unbuffered -r --arg names "$SECRET_NAMES" "${sf[@]}" '
    def uri: @uri | gsub("!"; "%21") | gsub("\\*"; "%2A") | gsub("\u0027"; "%27") | gsub("\\("; "%28") | gsub("\\)"; "%29");
    def big: utf8bytelength >= 8;   # bytes, as pkg/redact MinLen counts
    def b64: (utf8bytelength / 3 | floor * 4) as $k | @base64 | .[0:$k];
    ([$names | split(" ")[] | select(length > 0) | $ENV[.]? | select(type == "string")]
      + [$ARGS.named | to_entries[] | select(.key | startswith("sf_")) | .value]) as $raw
    | ([$raw[] | select(big) | ., rtrimstr("\n"), (select(contains("\n")) | split("\n")[] | rtrimstr("\r"))] | map(select(big)) | unique) as $v
    | ([$v[] | ., (@json | .[1:-1]), (@json | .[1:-1] | gsub("<"; "\\u003c") | gsub(">"; "\\u003e") | gsub("&"; "\\u0026")), uri, b64] | map(select(big)) | unique | sort_by(-length)) as $f
    | inputs | reduce $f[] as $s (.; split($s) | join("[redacted]"))'
}
# redact_stored FILE... : each regular file that holds a value is rewritten without it (same owner and mode: the rewrite goes through the same inode's name by mv of a copy in the same directory).
redact_stored() {
  local f t
  for f in "$@"; do
    [ -f "$f" ] && [ ! -L "$f" ] || continue
    t="$f.redact.$$"
    redact_filter < "$f" > "$t" 2>/dev/null && ! cmp -s "$f" "$t" && cp --attributes-only --preserve=mode "$f" "$t" 2>/dev/null && mv -f "$t" "$f"
    rm -f "$t"
  done
}
# redact_run_files : what a finished run leaves: its outbox and the harness's own session files (the CLI's and Pi's). Run at the end of start/deliver; the live streams were redacted as they were written.
redact_run_files() {
  local f
  find /outbox /state/home/.claude/projects /state/pi/sessions -type f -size -64M \( -name '*.jsonl' -o -name '*.json' -o -name '*.txt' -o -name '*.md' \) 2>/dev/null | while IFS= read -r f; do redact_stored "$f"; done
}

# --- the container's own limits (PAR-231). Written from an EXIT trap with shell builtins only: at the process limit no new process can be made, not even cat. FACTORY_CGROUP_DIR and
# FACTORY_LIMITS_FILE move the two ends for the test. The app reads the numbers; a file that is missing means "not known".
CGROUP_DIR="${FACTORY_CGROUP_DIR:-/sys/fs/cgroup}"; LIMITS_FILE="${FACTORY_LIMITS_FILE:-/outbox/limits.json}"
limits_write() {
  local k v max=null oom=null kill=null
  { while read -r k v; do [ "$k" = max ] && max="$v"; done < "$CGROUP_DIR/pids.events"; } 2>/dev/null
  { while read -r k v; do case "$k" in oom) oom="$v";; oom_kill) kill="$v";; esac; done < "$CGROUP_DIR/memory.events"; } 2>/dev/null
  printf '{"pids_max":%s,"oom":%s,"oom_kill":%s}\n' "$max" "$oom" "$kill" > "$LIMITS_FILE" 2>/dev/null
}
limits_watch() { rm -f "$LIMITS_FILE"; trap limits_write EXIT; }

# --- the broker's socket, as a loopback port (design 8.1 cmd/sockfwd)
SOCK=/run/factory/broker.sock
start_fwd() {
  [ -S "$SOCK" ] || return 0
  LPORT="$(rj .local_port)"; LPORT="${LPORT:-8900}"
  "$D/sockfwd" -listen "127.0.0.1:$LPORT" -sock "$SOCK" 2>> /outbox/sockfwd.err & FWD=$!
  local i; for i in $(seq 1 50); do ( exec 3<>"/dev/tcp/127.0.0.1/$LPORT" ) 2>/dev/null && return 0; sleep 0.1; done
  return 1
}
# local_get PATH : a GET through the forwarder, by bash's /dev/tcp (design 8.1: no curl needed for the ready path); prints the body
local_get() {
  exec 5<>"/dev/tcp/127.0.0.1/${LPORT:-8900}" || return 1
  printf 'GET %s HTTP/1.0\r\nHost: broker\r\nConnection: close\r\n\r\n' "$1" >&5
  timeout 40 cat <&5 | sed '1,/^\r*$/d'
  exec 5<&- 5>&-
}
# proxy_connect HOST PORT : does the egress proxy let this run CONNECT there? (a 200 from the proxy)
proxy_connect() {
  local px="${HTTPS_PROXY#http://}"; px="${px%/}"
  exec 4<>"/dev/tcp/${px%:*}/${px##*:}" || return 1
  printf 'CONNECT %s:%s HTTP/1.1\r\nHost: %s:%s\r\n\r\n' "$1" "$2" "$1" "$2" >&4
  local line=; read -r -t 10 line <&4; exec 4<&- 4>&-
  case "$line" in *" 200 "*) return 0;; esac; return 1
}
can_write() { local p="$1/.ready-probe.$$"; if ( : > "$p" ) 2>/dev/null; then rm -f "$p"; return 0; fi; return 1; }

# problem CLASS CODE TEXT : one problem object (pkg/ready.Problem)
problem() { jq -nc --arg c "$1" --arg k "$2" --arg t "$3" '{code:$k,class:$c,text:$t}'; }

# ready_verb OWN_PROBLEMS_JSON_ARRAY : writes /outbox/ready.json; exit 0 when ready
ready_verb() {
  local own="${1:-[]}" probs ans bu scheme hp
  mkdir -p /outbox; probs="$own"
  add() { probs="$(jq -c --argjson p "$1" '. + [$p]' <<<"$probs")"; }
  if [ -d /work ]; then
    case "${FACTORY_MODE:-}" in
      ro|brainstorm) can_write /work && add "$(problem configuration workdir_mode "The work directory is writable in a read-only run: the mount is wrong, so the run is not started.")";;
      rw) can_write /work || add "$(problem configuration workdir_mode "The work directory is read-only in a read-write run: the mount is wrong.")";;
    esac
  fi
  local checked='[]'
  if [ -S "$SOCK" ]; then
    if start_fwd; then
      ans="$(local_get /ready 2>/dev/null)"
      if [ -z "$ans" ] || ! jq -e . >/dev/null 2>&1 <<<"$ans"; then add "$(problem environment broker_down "The broker does not answer on its socket. It is asked again by itself.")"
      else probs="$(jq -c --argjson a "$ans" '. + ($a.problems // [])' <<<"$probs")"; checked="$(jq -c '.checked // []' <<<"$ans")"; fi
    else add "$(problem environment broker_down "The forwarder to the broker did not start in this container. It is asked again by itself.")"; fi
  elif [ -n "${FACTORY_BROKER:-}" ]; then add "$(problem environment broker_down "The broker has no socket for this run. It is asked again by itself.")"
  else checked='["no broker socket: nothing to prove"]'; fi
  # the stdio servers inside this environment (a browser's MCP): each one's probe is run ONCE here, in this container under the run's own flags, to prove it can start (design 10.1, backlog M5.5)
  local np i pr
  np="$(jq -r '(.probes // []) | length' "$ROLE" 2>/dev/null || echo 0)"
  for i in $(seq 0 $((np - 1))); do
    pr="$(jq -r --argjson i "$i" '.probes[$i] | map(@sh) | join(" ")' "$ROLE")"
    if ! ( cd /outbox && eval "timeout 40 $pr" >/dev/null 2>/outbox/probe.err ); then
      add "$(problem configuration mcp_cannot_start "A tool server of this environment did not start when it was tried once ($(head -c 200 /outbox/probe.err | tr '\n' ' ')). The environment's image or flags are wrong, or the browser's seccomp profile is out of date.")"
    fi
  done
  # the way out: one CONNECT to the provider's host through the proxy (design 10.1). Only for an https provider; a plain http one (the fake) has no CONNECT.
  bu="$(rj .base_url)"; scheme="${bu%%://*}"; hp="${bu#*://}"; hp="${hp%%/*}"
  if [ "$scheme" = https ] && [ -n "${HTTPS_PROXY:-}" ]; then
    local h="${hp%%:*}" p=443; case "$hp" in *:*) p="${hp##*:}";; esac
    proxy_connect "$h" "$p" || add "$(problem environment egress "The proxy does not let this run reach the provider host $h. Add it to the environment's egress list, or it is a fault of the proxy.")"
  fi
  jq -n --argjson p "$probs" --argjson c "$checked" '{ready:($p|length==0), problems:$p, checked:$c}' > /outbox/ready.json
  [ "$(jq '.problems|length' /outbox/ready.json)" = 0 ]
}

# --- running an agent process with its output translated while it runs
# run_streamed RAW FILTER CMD... : CMD runs in the background, stdout appended to RAW and, through the jq FILTER (applied to each parsed JSON line), to /outbox/events.jsonl. Sets CHILD, TRANS, FIFO.
# The agent's stdout and stderr both pass the redaction before they touch a file (raw stream, events, error file), so a run that is killed leaves nothing to clean.
# ask_with PROMPT: one argument of a program holds at most 128 KiB, so a long prompt (a memory merge) reaches the agent on stdin. Sets ASK (the prompt as an argument, or none) and STDIN.
ask_with() {
  ASK=("$1"); STDIN=
  [ "${#1}" -le 30000 ] && return 0   # characters; at four bytes each still under the limit
  STDIN="$(mktemp "${ASK_DIR:-/state/tmp}/prompt.XXXXXX")" && printf %s "$1" > "$STDIN" && ASK=()
}

run_streamed() {
  local raw="$1" filter="$2"; shift 2
  FIFO="$(mktemp -u /state/tmp/fifo.XXXXXX)"; mkfifo "$FIFO"; FIFOE="$FIFO.err"; mkfifo "$FIFOE"
  ( redact_filter < "$FIFO" | tee -a "$raw" | jq --unbuffered -Rc "(fromjson? // empty) | ($filter)" >> /outbox/events.jsonl 2>/dev/null ) & TRANS=$!
  ( redact_filter < "$FIFOE" >> "${ERRF:-/outbox/agent-err.txt}" 2>/dev/null ) & TRANSE=$!
  "$@" > "$FIFO" 2> "$FIFOE" < "${STDIN:-/dev/null}" & CHILD=$!
}
finish_streamed() { wait "$CHILD" 2>/dev/null; RC=$?; wait "$TRANS" "${TRANSE:-}" 2>/dev/null; rm -f "$FIFO" "${FIFOE:-}" ${STDIN:+"$STDIN"}; return 0; }

# supervise TURNS_FN : until CHILD ends. No cap by default (owner, 13 Nov): only a role.json that sets max_turns stops the child, with SIGTERM, when TURNS_FN counts that many. Sets CAP to "" | turn_cap.
# The only other limit on a run is the app's: the janitor's no-progress rule ends a run that has been silent for N minutes (pkg/progress).
supervise() {
  local fn="$1" maxt
  maxt="$(rj .max_turns)"; CAP=
  while [ -n "$maxt" ] && kill -0 "$CHILD" 2>/dev/null; do
    if [ "$("$fn")" -ge "$maxt" ] 2>/dev/null; then CAP=turn_cap; break; fi
    sleep 1 & wait $! 2>/dev/null
  done
  if [ -n "$CAP" ]; then kill -TERM "$CHILD" 2>/dev/null; emit wait "stopping: $CAP"; fi
  finish_streamed
}

# exit_class TEXT : the exit code for an error text (design 8.2: the context limit first, then 429/529/503, then 401/403, else 13). Prints "CODE[:stop_reason]".
exit_class() {
  case "$1" in *context_length*|*"context window"*|*"prompt is too long"*|*"Prompt is too long"*|*"maximum context"*) echo 15:context; return;; esac
  [ -n "$(limit_kind "$1")" ] && { echo 12; return; }
  case "$1" in
    429*|529*|503*|*"API Error: 429"*|*"API Error: 529"*|*"Request rejected (429)"*|*"not your usage limit"*|*overloaded*|*rate_limit*) echo 12;;
    401*|403*|*authentication*|*"Invalid bearer"*|*OAuth*) echo 11;;
    *) echo 13;;
  esac
}
# limit_kind TEXT : which limit of the model subscription TEXT says is reached (one that ends by itself: the card waits), empty when it says none. The one place this is recognised.
# The words are claude 2.1.311's; the last rule takes a text this list does not know. A seat or an admin's ban never resets: no limit; nor is a short throttle of the server, which says so.
limit_kind() {
  case "$1" in
    *"seat type"*|*"disabled by"*|*'limit is set to $0'*|*"not your usage limit"*) ;;
    *"session limit"*) echo "session limit";;
    *"weekly limit"*) echo "weekly limit";;
    *"Opus limit"*) echo "Opus limit";;
    *"Sonnet limit"*) echo "Sonnet limit";;
    *"spend limit"*) echo "spend limit";;
    *"usage limit"*|*"Usage limit"*|*"You've hit your "*|*"You've reached your "*|*"You're out of usage credits"*|*"You're out of extra usage"*|*"Your org is out of usage"*) echo "usage limit";;
    *limit*resets*|*Limit*resets*|*resets*limit*) echo "usage limit";;
  esac
}
# model_error TEXT : the model's server failed (HTTP 5xx, no connection): the run is a fault, but a result it had handed in before counts
model_error() { case "$1" in *"API Error: 5"[0-9][0-9]*|*"API Error: Connection"*|5[0-9][0-9]*) return 0;; esac; return 1; }
# limit_json TEXT EVENT : the report's "limit" for a run that ended on one (exit 12), empty for a plain overload. EVENT is the CLI's own rejected limit event, or empty.
limit_json() {
  local k ev="${2:-null}"; k="$(limit_kind "$1")"
  [ -z "$k" ] && [ "$ev" = null ] && return 0
  jq -nc --arg kind "$k" --arg text "${1:0:300}" --argjson ev "$ev" '{kind:(if $kind!="" then $kind else ({five_hour:"session limit",seven_day:"weekly limit",seven_day_opus:"Opus limit",seven_day_sonnet:"Sonnet limit"}[$ev.rateLimitType // ""] // "usage limit") end), resets_at:($ev.resetsAt // 0 | if type=="number" then floor else 0 end), text:$text}'
}
# a final statement for a run that cannot produce one (the last events, never nothing)
last_statement() { jq -rs '[.[]|select(.kind=="llm" and (.text//"")!="")]|last|.text // empty' /outbox/events.jsonl 2>/dev/null; }

# --- the answer (PAR-189). An agent that writes, uses a tool and writes again has said all of it, and the program's own "result" is only the last part.
# answer_text : stdin is a JSON array of the main conversation's blocks in order, {t:"text",text} and {t:"tool"}; stdout is every text, a blank line between. A remark (one short line of plain
# words said before a tool call) is a Markdown quote, which the thread draws muted. An answer that ends on a tool call says so. Over the reader's limit (pkg/chat replyMax, 256 KB) the
# oldest parts go, and a line says so. Nothing when there is no text.
answer_text() {
  jq -r 'def trim: sub("^\\s+";"") | sub("\\s+$";"");
    def size: map(utf8bytelength + 2) | add;
    def remark: length<=200 and (test("\n|^(#|[-*+] |[0-9]+[.)] |[|]|>|```)") | not);
    [.[] | if .t=="text" then .text |= trim else . end | select(.t=="tool" or .text!="")] as $b
    | [range(0; $b|length) as $i | $b[$i] | select(.t=="text") | .text as $s
       | if $b[$i+1].t=="tool" and ($s|remark) then "> " + $s else $s end] as $p
    | select($p|length>0)
    | ($p | until(length==1 or size<=250000; .[1:])) as $k
    | (if ($k|length) < ($p|length) then ["(Earlier parts of this answer were left out: it was too long.)"] else [] end) + $k
      + (if $b[-1].t=="tool" and all($b[] | select(.t=="text") | .text; remark) then ["(The agent ended this turn without a final answer.)"] else [] end)
    | join("\n\n")' 2>/dev/null
}

# --- what the run received (design v3 M4 §6.3, part of the harness contract): names only, never a value. Written after the agent program has ended, so it says what the harness saw.
skill_dirs() { local d; for d in /skills/*/; do [ -f "${d}SKILL.md" ] && echo "${d%/}"; done; return 0; }
received_write() { # SOURCE SKILLS-JSON TOOLS-JSON [REPO-SKILLS-JSON]
  local files envs f n
  files="$(for f in "$SECRETS_DIR"/*; do [ -f "$f" ] && echo "${f##*/}"; done | jq -Rsc 'split("\n")|map(select(length>0))')"
  envs="$(for n in $SECRET_NAMES; do [ -n "${!n:-}" ] && echo "$n"; done | jq -Rsc 'split("\n")|map(select(length>0))|unique')"
  jq -nc --arg s "$1" --argjson k "${2:-[]}" --argjson t "${3:-[]}" --argjson r "${4:-[]}" --argjson f "$files" --argjson e "$envs" \
    '{source:$s, skills:$k, repo_skills:$r, tools:$t, secret_files:$f, env_names:$e}' > /outbox/received.json 2>/dev/null || true
}
# report_limit JSON : put a run's limit into its result.json
report_limit() {
  [ -n "$1" ] && jq -c --argjson l "$1" '. + {limit:$l}' /outbox/result.json > /outbox/result.json.new 2>/dev/null && mv /outbox/result.json.new /outbox/result.json
  return 0
}
