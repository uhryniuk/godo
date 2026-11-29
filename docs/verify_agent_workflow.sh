#!/usr/bin/env bash
# Runs the documented agent+human loop end-to-end against a scratch HOME.
# Verifies docs/AGENT_WORKFLOW.md line by line. Exit 0 = the doc is true.
set -euo pipefail
cd "$(dirname "$0")/.."

SB="$(mktemp -d)"
HOME_DIR="$SB/home"
mkdir -p "$HOME_DIR"
# Preserve the Go module/build caches across the HOME override: otherwise
# `go build` re-downloads into the sandbox and its read-only cache dirs
# break cleanup's rm.
DEFAULT_GOMODCACHE="$(go env GOMODCACHE)"
DEFAULT_GOCACHE="$(go env GOCACHE)"
export HOME="$HOME_DIR"
export GOMODCACHE="$DEFAULT_GOMODCACHE"
export GOCACHE="$DEFAULT_GOCACHE"
go build -o "$SB/godo" .
G="$SB/godo"

cleanup() {
  "$G" shutdown >/dev/null 2>&1 || true
  chmod -R u+w "$SB" 2>/dev/null || true
  rm -rf "$SB"
}
trap cleanup EXIT

fail() { echo "VERIFY-FAIL: $*" >&2; exit 1; }

# ── 1. agent starts an interactive-ish server job ──
"$G" run --name srv -- sh -c 'sleep 0.3; echo "Listening on 8080"; while read -r line; do case "$line" in quit) echo bye ;; *) echo "got: $line" ;; esac; done' >/dev/null

# ── 2. readiness: return the moment the server logs its listening line ──
"$G" wait srv --until "Listening on" --timeout 10 || fail "readiness (--until) failed"

# ── 3. agent drives the job without a TTY ──
"$G" send srv "hello agent" >/dev/null || fail "send failed"
sleep 0.5
"$G" logs srv | grep -q "got: hello agent" || fail "sent bytes never reached the job"

# ── 4. human attaches over a PTY and detaches via Ctrl+X,d ──
printf 'echo hi-from-human\n\x18d' | "$G" attach srv >/dev/null 2>&1 || true
sleep 0.5
"$G" logs srv | grep -q "hi-from-human" || fail "human attach input never reached the job"

# ── 5. agent stops the job and waits for the terminal state ──
"$G" stop srv >/dev/null
set +e
"$G" wait srv --timeout 5
code=$?
set -e
[ "$code" = "1" ] || fail "wait after stop: exit $code, want 1 (cancelled)"

# ── 6. final state is queryable ──
"$G" list | grep -q "cancelled" || fail "job not visible as cancelled in list"

echo "AGENT-WORKFLOW-OK: the documented loop is true"
