#!/usr/bin/env bash
set -Eeuo pipefail

backend_pid=""
proxy_pid=""
helper_pid=""
agy_worker_pid=""

shutdown() {
  trap '' TERM INT
  if [[ -n "$proxy_pid" ]]; then
    kill -QUIT "$proxy_pid" 2>/dev/null || true
  fi
  if [[ -n "$helper_pid" ]]; then
    kill -TERM "$helper_pid" 2>/dev/null || true
  fi
  if [[ -n "$backend_pid" ]]; then
    kill -TERM "$backend_pid" 2>/dev/null || true
  fi
  if [[ -n "$agy_worker_pid" ]]; then
    kill -TERM "$agy_worker_pid" 2>/dev/null || true
  fi
  if [[ -n "$proxy_pid" ]]; then
    wait "$proxy_pid" 2>/dev/null || true
  fi
  if [[ -n "$helper_pid" ]]; then
    wait "$helper_pid" 2>/dev/null || true
  fi
  if [[ -n "$backend_pid" ]]; then
    wait "$backend_pid" 2>/dev/null || true
  fi
  if [[ -n "$agy_worker_pid" ]]; then
    wait "$agy_worker_pid" 2>/dev/null || true
  fi
}

trap 'shutdown; exit 143' TERM
trap 'shutdown; exit 130' INT

# This secret only authenticates container-local helper traffic. Generate it per
# container start unless operators explicitly provide a shared value. Never log it.
if [[ -z "${TK_REGISTER_CREDENTIAL_HELPER_TOKEN:-}" ]]; then
  TK_REGISTER_CREDENTIAL_HELPER_TOKEN="$(node -e 'process.stdout.write(require("node:crypto").randomBytes(32).toString("hex"))')"
fi
if [[ "${#TK_REGISTER_CREDENTIAL_HELPER_TOKEN}" -lt 32 ]]; then
  echo "TK_REGISTER_CREDENTIAL_HELPER_TOKEN must contain at least 32 characters." >&2
  exit 1
fi
export TK_REGISTER_CREDENTIAL_HELPER_TOKEN
export TK_REGISTER_CREDENTIAL_HELPER_URL="http://127.0.0.1:3003"
export TK_REGISTER_CHROME_TRANSPORT_BIN="${TK_REGISTER_CHROME_TRANSPORT_BIN:-/usr/local/bin/tk-credential-request}"

# Cookie authorization must not silently fall back to a different HTTP client.
"$TK_REGISTER_CHROME_TRANSPORT_BIN" --check > /dev/null

# Validate certificates and proxy configuration before starting the services.
nginx -t

node /opt/tk-register-credential-helper/src/server.mjs &
helper_pid=$!
TK_REGISTER_PROCESS_ROLE=web /usr/local/bin/tk-register-server &
backend_pid=$!

# The web process exclusively owns migrations. AGY starts after readiness and
# restarts independently: an AGY crash must not restart Claude or the web API.
# The supervisor forwards shutdown to whichever worker/backoff child is alive.
supervise_agy_worker() {
  local agy_child_pid="" agy_backoff=2 agy_started_at=0 agy_finished_at=0
  trap 'trap "" TERM INT; if [[ -n "$agy_child_pid" ]]; then kill -TERM "$agy_child_pid" 2>/dev/null || true; wait "$agy_child_pid" 2>/dev/null || true; fi; exit 0' TERM INT
  until curl --fail --silent --max-time 2 "http://127.0.0.1:${TK_REGISTER_PORT:-3002}/tk-register/healthz" > /dev/null; do
    sleep 1 &
    agy_child_pid=$!
    wait "$agy_child_pid" || true
    agy_child_pid=""
  done
  while true; do
    agy_started_at=$SECONDS
    TK_REGISTER_PROCESS_ROLE=agy-account-sync /usr/local/bin/tk-register-server &
    agy_child_pid=$!
    wait "$agy_child_pid" || true
    agy_child_pid=""
    agy_finished_at=$SECONDS
    if (( agy_finished_at - agy_started_at >= 60 )); then
      agy_backoff=2
    fi
    echo "AGY account worker stopped; restarting independently in ${agy_backoff}s." >&2
    sleep "$agy_backoff" &
    agy_child_pid=$!
    wait "$agy_child_pid" || true
    agy_child_pid=""
    if (( agy_backoff < 30 )); then
      agy_backoff=$((agy_backoff * 2))
      if (( agy_backoff > 30 )); then agy_backoff=30; fi
    fi
  done
}
supervise_agy_worker &
agy_worker_pid=$!
nginx -g 'daemon off;' &
proxy_pid=$!

# A failed helper, backend, or proxy must restart the entire container, not leave a
# partially functioning service running. Tini reaps orphaned child processes.
set +e
wait -n "$helper_pid" "$backend_pid" "$proxy_pid"
status=$?
set -e
shutdown
if [[ "$status" -eq 0 ]]; then
  status=1
fi
exit "$status"
