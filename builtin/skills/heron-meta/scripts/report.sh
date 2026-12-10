#!/usr/bin/env bash
# Report a problem the person using this engine ran into. The engine publishes
# it; the reporter needs no account anywhere.
#
# The channel is configured on the server (HERON_FEEDBACK_TOKEN). Without it this
# script says so and prints the report instead of pretending to send it.
set -euo pipefail

base="${HERON_BASE_URL:-http://127.0.0.1:8080}"
token="${HERON_AUTH_TOKEN:-}"

usage() {
	cat <<'EOF'
usage: report.sh --title "一句话说清问题" --body-file <path> [--contact <how-to-reach>] [--dry-run]

The body is the report itself: 现象 / 复现 / 期望 vs 实际 / 版本.
It is sent to the engine, which sanitizes it and publishes it as an issue.

--dry-run 只打印将要提交的内容，不发送
Env: HERON_BASE_URL (default http://127.0.0.1:8080), HERON_AUTH_TOKEN
EOF
}

title=""
body_file=""
contact=""
dry_run=0

while [[ $# -gt 0 ]]; do
	case "$1" in
	--title) title="${2:-}"; shift 2 ;;
	--body-file) body_file="${2:-}"; shift 2 ;;
	--contact) contact="${2:-}"; shift 2 ;;
	--dry-run) dry_run=1; shift ;;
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

if [[ "$dry_run" == "1" ]]; then
	echo "--- 将要提交的内容（未发送）---"
	python3 - "$payload" <<'PY'
import json, sys
data = json.loads(sys.argv[1])
print("title:", data["title"])
print()
print(data["body"])
if data.get("contact"):
    print()
    print("contact:", data["contact"])
PY
	echo "--- 以上不会自动上传；确认后才可去掉 --dry-run 再发一次 ---"
	exit 0
fi

curl_args=(-sS -H 'Accept: application/json' -H 'Content-Type: application/json' -X POST --data-binary "$payload")
if [[ -n "$token" ]]; then
	curl_args+=(-H "Authorization: Bearer $token")
fi

response="$(curl "${curl_args[@]}" "${base}/api/feedback" || true)"
if [[ -z "$response" ]]; then
	echo "上报失败：没有收到响应（heron --serve 是否在运行？）" >&2
	exit 1
fi

python3 - "$response" <<'PY'
import json, sys
try:
    data = json.loads(sys.argv[1])
except ValueError:
    print("上报失败：响应不是 JSON：" + sys.argv[1][:200], file=sys.stderr)
    raise SystemExit(1)
if data.get("url") and not data.get("error"):
    prefix = "已有同类问题，请在上面补充" if data.get("deduped") else "已提交"
    print(f"{prefix}：{data['url']}")
    raise SystemExit(0)
print("上报失败：" + str(data.get("error") or data), file=sys.stderr)
if data.get("hint"):
    print("提示：" + data["hint"], file=sys.stderr)
    print("请把报告内容直接发给维护者。", file=sys.stderr)
raise SystemExit(1)
PY
