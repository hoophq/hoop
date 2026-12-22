#!/usr/bin/env bash
# Fixture tests for ai-disclosure.sh. Each case feeds one tool call to the
# hook and checks it allows (exit 0) or blocks (exit 2) the call.
#
# Usage: .claude/hooks/ai-disclosure_test.sh   (from the repo root)

set -uo pipefail

HOOK=$(cd "$(dirname "$0")" && pwd)/ai-disclosure.sh
export HOOP_AGENT=support HOOP_AGENT_OWNER=Rogerio HOOP_AGENT_SLACK_CHANNEL=C0SUPPORT
fail=0

# expect <want-exit> <name> <json>
expect() {
  local got
  "$HOOK" <<<"$3" >/dev/null 2>&1
  got=$?
  if [[ $got == "$1" ]]; then echo "ok   $2"; else echo "FAIL $2: exit $got, want $1"; fail=1; fi
}

slack() { # $1=channel $2=message
  jq -n --arg c "$1" --arg m "$2" '{tool_name:"mcp__Slack__slack_send_message",tool_input:{channel_id:$c,message:$m}}'
}
ISSUE='{"id":"7b0d6f3e-52a1-4c8e-9f1d-2a6b8c4e1f90"}'
comment() { jq -n --arg b "$1" --argjson i "$ISSUE" '{tool_name:"mcp__Linear__PostComment",tool_input:{target:({type:"Issue"}+$i),body:$b}}'; }
issue() { jq -n --argjson i "$1" --argjson id "$ISSUE" '{tool_name:"mcp__Linear__UpdateIssue",tool_input:({issue:$id}+$i)}'; }
call() { jq -n --arg t "$1" '{tool_name:$t,tool_input:{}}'; }

SESSION=https://claude.ai/code/session_012QTQK2LmDLxNGCeRTAu1aQ
SLACK_OK=$'🤖 *Agente de suporte (IA)* · conta do Rogerio\n*Por quê:* ENG-1, preciso saber X\nSessão: '"$SESSION"$'\n\n@ana X acontece?'
LINEAR_OK=$'🤖 **Support agent (AI)** · posted from Rogerio\'s account\n**Why:** spec for ENG-1\nSession: '"$SESSION"$'\n\n## Goal'

expect 0 "slack: disclosed post in the agent channel" "$(slack C0SUPPORT "$SLACK_OK")"
expect 2 "slack: other channel" "$(slack C0PRODUCT "$SLACK_OK")"
expect 2 "slack: direct message" "$(slack U02NTRQ0K1T "$SLACK_OK")"
expect 2 "slack: no AI marker" "$(slack C0SUPPORT 'X acontece?')"
expect 2 "slack: marker without (IA)" "$(slack C0SUPPORT "${SLACK_OK/(IA)/}")"
expect 2 "slack: no reason line" "$(slack C0SUPPORT "${SLACK_OK/Por quê:/}")"
expect 2 "slack: empty reason" "$(slack C0SUPPORT "${SLACK_OK/ENG-1, preciso saber X/}")"
expect 2 "slack: no session link" "$(slack C0SUPPORT "${SLACK_OK/$SESSION/}")"
expect 2 "slack: session text, not a link" "$(slack C0SUPPORT "${SLACK_OK/$SESSION/claude.ai/code/session_fake}")"
expect 0 "slack: read a thread" "$(call mcp__Slack__slack_read_thread)"
expect 2 "slack: create a canvas" "$(call mcp__Slack__slack_create_canvas)"
expect 0 "linear: disclosed comment" "$(comment "$LINEAR_OK")"
expect 2 "linear: comment without marker" "$(comment 'Spec here')"
expect 0 "linear: lowercase server name" "$(jq '.tool_name="mcp__linear__PostComment"' <<<"$(comment "$LINEAR_OK")")"
expect 0 "linear: add a label" "$(issue '{"labels":[{"type":"add","labels":[{"name":"agent:working"}]}]}')"
expect 0 "linear: state, labels and a link" "$(issue '{"state":{"name":"In Review"},"labels":[{"type":"remove","labels":[{"name":"agent:working"}]}],"links":[{"url":"https://x.slack.com/a","title":"t"}]}')"
expect 2 "linear: change priority" "$(issue '{"priority":1}')"
expect 2 "linear: change assignee" "$(issue '{"assignee":null}')"
expect 2 "linear: sync a Slack thread" "$(issue '{"shouldSyncSlackThread":true}')"
expect 2 "linear: rewrite the title" "$(issue '{"title":"new"}')"
expect 2 "linear: rewrite the description" "$(issue '{"description":"new"}')"
expect 2 "linear: patch the description" "$(issue '{"description":[{"type":"patch","value":"x"}]}')"
expect 2 "linear: create an issue" "$(call mcp__Linear__CreateIssue)"
expect 2 "linear: update issues in bulk" "$(call mcp__Linear__BulkUpdateIssue)"
for t in SearchEntities RetrieveEntities DescribeEntityTypes ListIssues ListReleases QueryIssueActivity ReadFile; do
  expect 0 "linear: read with $t" "$(call "mcp__Linear__$t")"
done
for t in PrepareFileUpload CreateFile CreateAttachmentFromUpload; do
  expect 0 "linear: attach with $t" "$(call "mcp__Linear__$t")"
done
expect 2 "linear: edit a comment" "$(jq '.tool_name="mcp__Linear__EditComment"' <<<"$(comment "$LINEAR_OK")")"
expect 2 "linear: delete a comment" "$(call mcp__Linear__DeleteComment)"
expect 2 "linear: a write named like a read" "$(call mcp__Linear__ListAndArchiveIssues)"
expect 2 "linear: old tool name" "$(jq '.tool_name="mcp__Linear__save_comment"' <<<"$(comment "$LINEAR_OK")")"
expect 0 "other tools are not checked" "$(call Bash)"

HOOP_AGENT= expect 0 "interactive session: not checked" "$(slack C0PRODUCT 'hello')"
HOOP_AGENT_SLACK_CHANNEL= expect 2 "channel unset: slack refused" "$(slack C0SUPPORT "$SLACK_OK")"

exit $fail
