#!/usr/bin/env bash
# Read-only audit of .agents/ definition text: session-facing candidates,
# cross-file duplicate lines, and file inventory for manual review.
# Usage: heron skill heron-meta scripts/audit.sh [workspace_root]
set -euo pipefail

root="${1:-.}"
abs_root="$(cd "$root" && pwd)"
agents_dir="$abs_root/.agents"

if [[ ! -d "$agents_dir" ]]; then
	echo "no .agents directory under: $abs_root" >&2
	exit 1
fi

cd "$abs_root"

files=()
while IFS= read -r -d '' f; do
	files+=("$f")
done < <(
	find \
		.agents/agents .agents/teams .agents/skills .agents/rules \
		-type f \( -name '*.md' -o -name '*.yml' -o -name '*.yaml' \) \
		-not -path '*/knowledge/*' -not -path './.agents/data/*' -print0 2>/dev/null | sort -z
)

if [[ ${#files[@]} -eq 0 ]]; then
	echo "no agent/team/skill/rule files under: $agents_dir"
	exit 0
fi

echo "== inventory (${#files[@]} files) =="
for f in "${files[@]}"; do
	printf '%6s  %s\n' "$(wc -l <"$f")" "${f#./}"
done

echo
echo "== session-facing candidates (high-precision markers; each hit still needs a judgement) =="
grep -nHE '本次会话|当前会话|这次会话|本次对话|这次对话|刚才|按要求|按你的|上一版|之前那版|之前版本|今天|昨天|上周|昨晚|早上' "${files[@]}" || true

echo
echo "== duplicated lines across files (normalized, >= 24 chars) =="
awk '
function norm(s) {
	gsub(/^[ \t]+/, "", s)
	gsub(/^[-*]+[ \t]+/, "", s)
	gsub(/^[0-9]+[. \t]+/, "", s)
	gsub(/[ \t]+/, " ", s)
	gsub(/[ \t]+$/, "", s)
	return s
}
{
	l = norm($0)
	if (length(l) < 24) next
	if (l ~ /^#/ || l ~ /^```/ || l ~ /^\|/) next
	if (!(l in order)) { n++; order[n] = l; fc[l] = 0 }
	if (!((l SUBSEP FILENAME) in seen)) { seen[l SUBSEP FILENAME] = 1; fc[l]++ }
	loc[l] = (loc[l] == "" ? FILENAME ":" FNR : loc[l] ", " FILENAME ":" FNR)
}
END {
	for (i = 1; i <= n; i++) {
		l = order[i]
		if (fc[l] >= 2) printf "%s\n  -> %s\n", l, loc[l]
	}
}' "${files[@]}"
