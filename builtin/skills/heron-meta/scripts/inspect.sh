#!/usr/bin/env bash
# Read-only access to a running engine's configuration snapshot and session
# record. Both endpoints exist only under `heron --serve`; without it the script
# says so instead of guessing at file layouts.
set -euo pipefail

base="${HERON_BASE_URL:-http://127.0.0.1:8080}"
token="${HERON_AUTH_TOKEN:-}"

usage() {
	cat <<'EOF'
usage: inspect.sh config
       inspect.sh record [flow_session_id]
       inspect.sh sessions

HERON_BASE_URL  base URL of a running `heron --serve` (default http://127.0.0.1:8080)
HERON_AUTH_TOKEN  bearer token, when the server binds beyond localhost
HERON_FLOW_SESSION_ID  flow session id for `record` when the argument is omitted
EOF
}

call() {
	local path="$1"
	local curl_args=(-sS -f -H 'Accept: application/json')
	if [[ -n "$token" ]]; then
		curl_args+=(-H "Authorization: Bearer $token")
	fi
	if ! curl "${curl_args[@]}" "${base}${path}"; then
		echo "request failed: ${base}${path} (is \`heron --serve\` running?)" >&2
		exit 1
	fi
}

cmd="${1:-}"
case "$cmd" in
config)
	call /api/config
	;;
record)
	id="${2:-${HERON_FLOW_SESSION_ID:-}}"
	if [[ -z "$id" ]]; then
		echo "record needs a flow session id (argument or HERON_FLOW_SESSION_ID)" >&2
		usage >&2
		exit 2
	fi
	call "/api/sessions/${id}/record"
	;;
sessions)
	call /api/sessions
	;;
*)
	usage >&2
	exit 2
	;;
esac
