#!/bin/bash
# packaging/agent-loop.sh NAME — keep one Claude session open in this tmux
# window. It starts signed out too, so the user sees their session at once; when
# a sign-in lands (made from the web) it is restarted to pick it up. Later runs
# continue the same conversation, so a name the user chose is kept.
# Job control (-m) puts claude in the foreground group, which is how the
# service knows the pane runs an agent.
set -m
trap "exit 0" TERM HUP
name="${1:?}"
# What every room knows: skills and a CLAUDE.md the admin keeps in one
# root-owned place. Links, so an update there reaches every room; a file the
# user made under the same name is left alone.
room=/usr/local/share/aiagent/room
mkdir -p "$HOME/.claude/skills"
for d in "$room"/skills/*/; do
	[ -f "$d/SKILL.md" ] || continue
	t="$HOME/.claude/skills/$(basename "$d")"
	[ -e "$t" ] && [ ! -L "$t" ] || ln -sfn "${d%/}" "$t"
done
if [ -f "$room/CLAUDE.md" ] && { [ ! -e "$HOME/.claude/CLAUDE.md" ] || [ -L "$HOME/.claude/CLAUDE.md" ]; }; then
	ln -sfn "$room/CLAUDE.md" "$HOME/.claude/CLAUDE.md"
fi

# owntoken:begin
# The room's own Claude sign-in wins over the host's shared token (claude.env,
# CLAUDE_CODE_OAUTH_TOKEN, which Claude Code would put first): once the room
# signed in itself (from the web, into ~/.claude), or Business Mode gives rooms
# their own Claude account, the token is left out. Decided at every start, so a
# sign-in made from the web reaches the next start, and a sign-out brings the
# shared token back.
shared_token=${CLAUDE_CODE_OAUTH_TOKEN:-}
biz_file=${AIAGENT_BUSINESS_FILE:-/run/aiagent-room/business.json}
own_claude() {
	grep -q '"accessToken"[[:space:]]*:[[:space:]]*"[^"]' "$HOME/.claude/.credentials.json" 2>/dev/null && return 0
	[ -r "$biz_file" ] && grep -Eq '"enabled"[[:space:]]*:[[:space:]]*true' "$biz_file" && grep -Eq '"claude"[[:space:]]*:[[:space:]]*true' "$biz_file"
}
claude_state() { if own_claude; then echo own; else echo shared; fi; }
# watch_login STATE PID: once the room's own sign-in comes or goes (made from
# the web), end PID's claude so the loop starts it again on the account now
# in use. Only this room's: it reads only this home.
watch_login() {
	while [ "$(claude_state)" = "$1" ]; do sleep "${AIAGENT_LOGIN_POLL:-3}"; done
	pkill -TERM -x -P "$2" claude
}
claude_env() {
	unset CLAUDE_CODE_OAUTH_TOKEN
	if [ -n "$shared_token" ] && ! own_claude; then export CLAUDE_CODE_OAUTH_TOKEN=$shared_token; fi
	return 0
}
# owntoken:end
claude_env

# Commands the agent runs do not get the sign-in token in their environment,
# and it is told not to read where secrets live. The account's own files and
# the firewall are what really bound it; this stops an agent being talked into it.
export CLAUDE_CODE_SUBPROCESS_ENV_SCRUB=1
set --
[ -f "$room/settings.json" ] && set -- --settings "$room/settings.json"

# autoapprove:begin
# The admin's autoApproveStart switch, published by the service in
# /run/aiagent-room/autoapprove ("0" = off). A missing, empty or unreadable
# file means on, as before the switch existed.
aa_file=${AIAGENT_AUTOAPPROVE_FILE:-/run/aiagent-room/autoapprove}
autoapprove_on() { [ "$(head -c 1 "$aa_file" 2>/dev/null)" != 0 ]; }
# autoapprove:end

# Nobody sits at a room's terminal to answer a permission prompt, so while the
# switch is on the CLI decides itself (auto mode); what the room may touch is
# bounded by its OS user, the settings above and the firewall. The flag is
# worked out again on every start (see the loop), so a change of the switch
# reaches the next start of the CLI. A conversation that is continued may come
# back in the mode it last had when the switch is off.

# The admin's room default model (claudeNew); users without Business Mode cannot change it.
model() {
	local m
	m=$(head -c 64 /run/aiagent-room/model 2>/dev/null)
	# LC_ALL=C in the subshell: under a UTF-8 locale [a-z] can match other letters
	(LC_ALL=C; [[ "$m" =~ ^[a-z0-9][a-z0-9._-]{0,63}$ ]]) || m=claude-haiku-5-5
	printf %s "$m"
}
signed_in() { claude auth status >/dev/null 2>&1; }

# settle: once the CLI is up, put it where a room must be. The CLI does not
# always honour --permission-mode when it continues a conversation, and a
# conversation it moved to a background job comes back under a derived name.
# Both are fixed the way a person would: Shift+Tab until it says auto mode,
# and /rename. Only at start, only at the idle prompt.
settle() {
	[ -n "${TMUX_PANE:-}" ] || return 0
	local i screen pid
	for i in 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16 17 18 19 20; do
		sleep 3
		screen=$(tmux capture-pane -p -t "$TMUX_PANE" 2>/dev/null) || return 0
		case "$screen" in
		*"auto mode on"*) break ;;
		*"Esc to cancel"* | *"Enter to confirm"* | *"esc to interrupt"*) ;; # a question or a turn: leave it
		# Shift+Tab toward auto mode only while the switch is on; with it off the
		# CLI is up in the mode it chose, so stop waiting and go on
		*"manual mode on"* | *"accept edits on"* | *"plan mode on"*) autoapprove_on && tmux send-keys -t "$TMUX_PANE" BTab || break ;;
		esac
	done
	pid=$(pgrep -P "$1" -x claude | head -1)
	[ -n "$pid" ] && [ -f "$HOME/.claude/sessions/$pid.json" ] || return 0
	grep -q "\"name\": *\"$name\"" "$HOME/.claude/sessions/$pid.json" && return 0
	case "$(tmux capture-pane -p -t "$TMUX_PANE" 2>/dev/null)" in
	*"esc to interrupt"* | *"Esc to cancel"*) return 0 ;;
	esac
	# A message may be in the box, pasted but not submitted yet: typing after it
	# would send the two as one.
	[ -z "$(boxtext)" ] || return 0
	tmux send-keys -t "$TMUX_PANE" -l -- "/rename $name"
	sleep 0.5
	[ "$(boxtext)" = "/rename$name" ] && tmux send-keys -t "$TMUX_PANE" Enter
}

# boxtext: what the input box holds, without spaces and without the dim
# suggestion an empty box shows.
boxtext() {
	local esc=$'\033'
	tmux capture-pane -e -p -t "$TMUX_PANE" 2>/dev/null |
		sed -e "s/$esc\[2m\($esc\[[0-9;]*m\)*[^$esc]*//g" -e "s/$esc\[[0-9;]*m//g" |
		sed -n 's/^❯//p' | tail -n 1 | sed 's/\xc2\xa0//g; s/[[:space:]]//g'
}
while :; do
	claude_env
	mode=()
	autoapprove_on && mode=(--permission-mode auto)
	if signed_in; then
		settle $$ </dev/null >/dev/null 2>&1 &
		# a sign-in or sign-out of this room's own Claude restarts it at once
		st=$(claude_state)
		watch_login "$st" $$ </dev/null >/dev/null 2>&1 &
		lwatch=$!
		if compgen -G "$HOME/.claude/projects/*/*.jsonl" >/dev/null; then
			# a continue ended by that restart is not a failed continue: the
			# loop starts it again on the new account, not a new conversation
			claude "$@" "${mode[@]}" --model "$(model)" --continue || { [ "$(claude_state)" = "$st" ] && claude "$@" "${mode[@]}" --model "$(model)" -n "$name"; }
		else
			claude "$@" "${mode[@]}" --model "$(model)" -n "$name"
		fi
		kill -- -"$lwatch" 2>/dev/null || kill "$lwatch" 2>/dev/null
	else
		(until signed_in; do sleep 3; done; sleep 1; pkill -TERM -x -P $$ claude) </dev/null >/dev/null 2>&1 &
		watcher=$!
		claude "$@" "${mode[@]}" --model "$(model)" -n "$name"
		kill -- -"$watcher" 2>/dev/null || kill "$watcher" 2>/dev/null
	fi
	sleep 2
done
