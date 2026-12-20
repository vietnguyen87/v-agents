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

# Refuses a binary built from another commit than the checkout's HEAD, so a forgotten rebuild
# never ships old code. Go records the commit in the binary (vcs.revision); uncommitted
# changes (vcs.modified=true) are allowed with a warning, for trying a local fix.
check_build() {
  local repo info rev head
  repo="$(dirname "$SRC")/.."
  command -v go >/dev/null || { echo "warning: go not on PATH, build commit not checked" >&2; return 0; }
  info=$(go version -m "$SRC" 2>/dev/null || true)
  rev=$(awk '$2 ~ /^vcs.revision=/ { sub(/^vcs.revision=/, "", $2); print $2 }' <<<"$info")
  head=$(git -C "$repo" rev-parse HEAD 2>/dev/null || true)
  if [ -z "$rev" ] || [ -z "$head" ]; then
    echo "warning: build commit unknown (binary or checkout has no git info), not checked" >&2
    return 0
  fi
  if [ "$rev" != "$head" ]; then
    echo "bin/hostd was built from ${rev:0:7}, the checkout is at ${head:0:7}; rebuild: go build -o bin/hostd ./cmd/hostd" >&2
    exit 1
  fi
  if grep -q 'vcs.modified=true' <<<"$info"; then
    echo "warning: bin/hostd includes uncommitted changes on top of ${head:0:7}" >&2
  fi
  BUILD_REV=${head:0:7}
}

# Waits until the restarted hostd answers /health on one of its listening addresses. A binary
# that exits on start (bad config, failed migration) would otherwise be restarted by launchd
# every 10 s while `install` reported success.
check_health() {
  local i pid addr scheme
  for i in $(seq 1 40); do
    pid=$(launchctl print "$DOMAIN/$LABEL" 2>/dev/null | awk '$1 == "pid" { print $3; exit }' || true)
    if [ -n "$pid" ]; then
      for addr in $(lsof -nP -a -p "$pid" -iTCP -sTCP:LISTEN -Fn 2>/dev/null | sed -n 's/^n//p' | sed 's/^\*:/127.0.0.1:/'); do
        for scheme in http https; do
          if curl -fsSg -k -m 2 "$scheme://$addr/health" >/dev/null 2>&1; then
            echo "hostd ${BUILD_REV:-} is up (pid $pid, $scheme://$addr/health)"
            return 0
          fi
        done
      done
    fi
    sleep 0.5
  done
  echo "hostd did not answer /health within 20 s; last log lines:" >&2
  tail -n 20 "$LOG" >&2 || true
  return 1
}

install() {
  [ -x "$SRC" ] || { echo "build first: go build -o bin/hostd ./cmd/hostd" >&2; exit 1; }
  command -v tmux >/dev/null || { echo "tmux not found on PATH" >&2; exit 1; }
  check_build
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
  check_health
}

case "${1:-}" in
  install) install ;;
  uninstall) stop_agent; rm -f "$PLIST"; echo "removed $LABEL (the copied binary stays in $WS/bin)" ;;
  status) launchctl print "$DOMAIN/$LABEL" 2>/dev/null | grep -E '^\s*(state|pid|last exit code) =' || echo "$LABEL is not loaded" ;;
  *) echo "usage: $0 install|uninstall|status" >&2; exit 2 ;;
esac
