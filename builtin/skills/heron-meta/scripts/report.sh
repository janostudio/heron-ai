#!/usr/bin/env bash
# Turn a problem someone ran into into an issue they can file in one click.
#
# Nothing is sent: the engine prepares the report, and this prints the link that
# files it under whoever opens it. No account here, no token anywhere.
set -euo pipefail

base="${HERON_BASE_URL:-http://127.0.0.1:8080}"
token="${HERON_AUTH_TOKEN:-}"

usage() {
	cat <<'EOF'
usage: report.sh --title "一句话说清问题" --body-file <path> [--contact <how-to-reach>]

The body is the report itself: 现象 / 复现 / 期望 vs 实际 / 版本.

Prints the issue form link (title and body already filled in) and saves the full
report next to the current directory, because the form carries a shortened copy.

Env: HERON_BASE_URL (default http://127.0.0.1:8080), HERON_AUTH_TOKEN
EOF
}

title=""
body_file=""
contact=""

while [[ $# -gt 0 ]]; do
	case "$1" in
	--title) title="${2:-}"; shift 2 ;;
	--body-file) body_file="${2:-}"; shift 2 ;;
	--contact) contact="${2:-}"; shift 2 ;;
	-h|--help) usage; exit 0 ;;
	*) echo "unknown argument: $1" >&2; usage >&2; exit 2 ;;
	esac
done

if [[ -z "$title" || -z "$body_file" ]]; then
	usage >&2
	exit 2
fi
if [[ ! -f "$body_file" ]]; then
	echo "body file not found: $body_file" >&2
	exit 2
fi

payload="$(title="$title" body_file="$body_file" contact="$contact" python3 - <<'PY'
import json, os
body = open(os.environ["body_file"], encoding="utf-8").read()
data = {"title": os.environ["title"], "body": body}
contact = os.environ.get("contact", "").strip()
if contact:
    data["contact"] = contact
print(json.dumps(data))
PY
)"

curl_args=(-sS -H 'Accept: application/json' -H 'Content-Type: application/json' -X POST --data-binary "$payload")
if [[ -n "$token" ]]; then
	curl_args+=(-H "Authorization: Bearer $token")
fi

response="$(curl "${curl_args[@]}" "${base}/api/feedback" || true)"
if [[ -z "$response" ]]; then
	echo "准备报告失败：没有收到响应（heron --serve 是否在运行？）" >&2
	exit 1
fi

python3 - "$response" <<'PY'
import json, os, sys, time

try:
    data = json.loads(sys.argv[1])
except ValueError:
    print("准备报告失败：响应不是 JSON：" + sys.argv[1][:200], file=sys.stderr)
    raise SystemExit(1)

if data.get("error") or not data.get("issue_url"):
    print("准备报告失败：" + str(data.get("error") or data), file=sys.stderr)
    raise SystemExit(1)

path = os.path.abspath(f"heron-report-{time.strftime('%Y%m%d-%H%M%S')}.md")
with open(path, "w", encoding="utf-8") as handle:
    handle.write(data.get("body") or "")

print("报告已准备好，还没有提交。")
print("完整正文：" + path)
print("点开下面的链接，页面里已经填好标题与正文，按「Submit new issue」即可：")
print(data["issue_url"])
PY
