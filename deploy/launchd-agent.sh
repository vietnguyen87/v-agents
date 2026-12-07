#!/usr/bin/env bash
# Runs hostd as a macOS launchd user agent: started at login, restarted if it exits.
#
#   deploy/launchd-agent.sh install    copy bin/hostd and (re)start the agent
#   deploy/launchd-agent.sh uninstall  stop the agent and remove it
#   deploy/launchd-agent.sh status     show whether launchd is running it
#
# The binary is copied to ~/.personal-ai-workspace/bin because launchd agents may not
# read ~/Documents, ~/Desktop or ~/Downloads (macOS privacy protection). Run `install`
# again after every rebuild. Stopping hostd never stops agents: they keep running in tmux.
set -euo pipefail

LABEL=com.personal-ai-workspace.hostd
WS="$HOME/.personal-ai-workspace"
BIN="$WS/bin/hostd"
PLIST="$HOME/Library/LaunchAgents/$LABEL.plist"
LOG="$WS/hostd.log"
DOMAIN="gui/$(id -u)"
SRC="$(cd "$(dirname "$0")/.." && pwd)/bin/hostd"

# launchd starts agents with a minimal PATH. Agents run builds and tests (go, npm, cargo, …)
# besides tmux, git, claude and codex, so hostd gets the PATH of the terminal that runs
# `install`: a snapshot, so run `install` again after changing toolchains. Only absolute
# paths to existing directories are kept ("." or an empty entry would run files from
# whatever directory a command happens to be in).
agent_path() {
  local dirs=() dir
  local IFS=:
  for dir in $PATH; do
    if [[ "$dir" == /* && -d "$dir" ]]; then dirs+=("$dir"); fi
  done
  unset IFS
  dirs+=(/opt/homebrew/bin /usr/local/bin /usr/bin /bin /usr/sbin /sbin)
  printf '%s\n' "${dirs[@]}" | awk '!seen[$0]++' | paste -sd: -
}

xml_escape() { sed -e 's/&/\&amp;/g' -e 's/</\&lt;/g' -e 's/>/\&gt;/g' <<<"$1"; }

# bootout returns as soon as launchd has sent SIGTERM; the label stays loaded until hostd has
# finished shutting down (up to 5 s), and a bootstrap in that window fails with
# "Bootstrap failed: 5: Input/output error". Wait until launchd no longer knows the label.
# 25 s covers launchd's own 20 s limit before it kills the process.
stop_agent() {
  launchctl bootout "$DOMAIN/$LABEL" 2>/dev/null || true
  local i
  for i in $(seq 1 50); do
    launchctl print "$DOMAIN/$LABEL" >/dev/null 2>&1 || return 0
    sleep 0.5
  done
  echo "$LABEL did not stop within 25 s; see launchctl print $DOMAIN/$LABEL" >&2
  return 1
}

install() {
  [ -x "$SRC" ] || { echo "build first: go build -o bin/hostd ./cmd/hostd" >&2; exit 1; }
  command -v tmux >/dev/null || { echo "tmux not found on PATH" >&2; exit 1; }
  mkdir -p "$WS/bin" "$(dirname "$PLIST")"
  stop_agent
  # Also stop a daemon started by hand, so the agent can take the port. Only the listening
  # process: agents run under `hostd run-agent` processes that must keep running.
  local pids
  pids=$(lsof -nP -a -c hostd -iTCP -sTCP:LISTEN -t 2>/dev/null || true)
  if [ -n "$pids" ]; then kill $pids; sleep 2; fi
  cp "$SRC" "$BIN.new" && mv "$BIN.new" "$BIN"
  cat >"$PLIST" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>$LABEL</string>
  <key>ProgramArguments</key><array><string>$(xml_escape "$BIN")</string></array>
  <key>WorkingDirectory</key><string>$(xml_escape "$WS")</string>
  <key>EnvironmentVariables</key><dict>
    <key>PATH</key><string>$(xml_escape "$(agent_path)")</string>
  </dict>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
  <key>ThrottleInterval</key><integer>10</integer>
  <key>StandardOutPath</key><string>$(xml_escape "$LOG")</string>
  <key>StandardErrorPath</key><string>$(xml_escape "$LOG")</string>
</dict>
</plist>
EOF
  plutil -lint "$PLIST" >/dev/null
  launchctl bootstrap "$DOMAIN" "$PLIST"
  echo "installed $LABEL ($BIN); log: $LOG"
}

case "${1:-}" in
  install) install ;;
  uninstall) stop_agent; rm -f "$PLIST"; echo "removed $LABEL (the copied binary stays in $WS/bin)" ;;
  status) launchctl print "$DOMAIN/$LABEL" 2>/dev/null | grep -E '^\s*(state|pid|last exit code) =' || echo "$LABEL is not loaded" ;;
  *) echo "usage: $0 install|uninstall|status" >&2; exit 2 ;;
esac
