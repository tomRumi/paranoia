# harness/claude/stream.sh: what the Claude CLI's stream-json says about a run, read by harness/claude/run (and by cmd/ao's tests). $RAW is the stream, $ERRF the CLI's stderr.
# the error text of the run, from the result event (stderr only when there is none: a notice on stderr beside a good result is not an error)
err_text() {
  local t; t="$(jq -rs '[.[]|select(.type=="result")]|last|if . == null then "NORESULT" elif .is_error then ((.subtype // "") + " " + (.result // "") + (if .api_error_status and ((.result // "")|contains("API Error")|not) then " API Error: \(.api_error_status)" else "" end)) else "" end' "$RAW" 2>/dev/null)"
  [ "$t" = NORESULT ] && t="no result event $(tail -c 400 "$ERRF" 2>/dev/null)"
  echo "$t"
}
# the CLI's last word on the subscription's limit, when that word refuses requests (rate_limit_info of its last rate_limit_event); else empty. With paid extra usage it says "rejected"
# while the requests are served (isUsingOverage): no refusal.
rejected_event() { jq -cs '[.[]|select(.type=="rate_limit_event")]|last|.rate_limit_info|select(.status=="rejected" and .isUsingOverage!=true)' "$RAW" 2>/dev/null; }
# run_limit CODE TEXT : the limit of a run that ended on one, empty otherwise. Only exit 12 says it did: the event names the kind and the time, it never makes a fault a wait.
run_limit() { [ "$1" = 12 ] && limit_json "$2" "$(rejected_event)"; return 0; }
# true when the CLI marked its last answer of the MAIN conversation "model_not_found": the provider does not know the run's model. A subagent's own events (parent_tool_use_id set) and
# the same words inside a tool result do not count.
model_unknown() {
  jq -es '[.[]|select(.type=="assistant" and .parent_tool_use_id==null)]|last|.error=="model_not_found"' "$RAW" >/dev/null 2>&1
}
# PAR-58: what one run used. The CLI's `modelUsage` covers every model and subagent of the SESSION, so the run's share is the last result's minus what the session had before the run:
# the last `cost-state` line the CLI wrote in its session file (it goes on from that line when it resumes).
TOKENS='def tokens: if type=="object" and all(.[]; [.inputTokens,.outputTokens,.cacheReadInputTokens,.cacheCreationInputTokens]|all(type=="number")) then {in:([.[]|.inputTokens+.cacheReadInputTokens+.cacheCreationInputTokens]|add // 0), out:([.[]|.outputTokens]|add // 0), cache:([.[]|.cacheReadInputTokens]|add // 0)} else null end;'
# cost_base SESSIONFILE : the session's totals before the run; zeros when the CLI saved none, null when the last saved line cannot be read
cost_base() {
  local line=; [ -f "$1" ] && line="$(grep '^{"type":"cost-state"' "$1" | tail -n 1)"
  [ -n "$line" ] || { echo '{"in":0,"out":0,"cache":0}'; return; }
  jq -c "$TOKENS"' .modelUsage|tokens' <<<"$line" 2>/dev/null || echo null
}
# the run's result.json. A run without a result event, or whose share cannot be told, has no counts at all: unknown, never zero. answered_model is the model the last answer of the main conversation names; the CLI's own "<synthetic>" messages name none.
report_json() { # stop-reason summary model session-note turns base
  jq -s --argjson base "${6:-null}" --arg stop "$1" --arg sum "$2" --arg model "$3" --arg note "$4" --argjson turns "$5" "$TOKENS"' . as $all | ([$all[]|select(.type=="assistant" and .parent_tool_use_id==null)|.message.model|select(. != null and . != "<synthetic>")]|last) as $answered | [.[]|select(.type=="result")]|last|{session_note:$note, session:.session_id, model:$model, turns:$turns, tool_calls:([$all[]|select(.type=="assistant")|.message.content[]?|select(.type=="tool_use")]|length), cost_usd:.total_cost_usd, stop_reason:$stop, exit:0, summary:$sum} + (if $answered then {answered_model:$answered} else {} end)
    + ((.modelUsage|tokens) as $t | if $t == null or $base == null then {} else {input_tokens:($t.in-$base.in), output_tokens:($t.out-$base.out), cache_tokens:($t.cache-$base.cache)} | if any(.[]; . < 0) then {} else . + {model_calls:([$all[]|select(.type=="assistant" and .message.model != "<synthetic>")|.message.id|select(. != null)]|unique|length)} end end)' "$RAW"
}
