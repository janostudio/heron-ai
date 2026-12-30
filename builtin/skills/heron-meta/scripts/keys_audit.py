#!/usr/bin/env python3
# Read-only candidate scan of .agents/ definitions for the checks
# --check-config does not report: rule frontmatter and scope, rule and skill
# references, orphan directories, models.json keys and base_url shape.
# Prints candidates only — judging each one stays with the reader; changes nothing.
#
# Usage: heron skill heron-meta scripts/keys_audit.py [workspace_root]

import json
import os
import re
import sys

BUILTIN_SKILLS = {
    "find-skills",
    "heron-ai-config",
    "heron-eval",
    "heron-meta",
    "heron-prompt",
    "skill-creator",
}

# Shipped by the engine (builtin/agents, builtin/teams): a workspace may hold
# private knowledge directories for them without shipping a definition of its own.
BUILTIN_AGENTS = {"meta"}
BUILTIN_TEAMS = {"meta"}

RULE_KEYS = {"id", "scope", "paths"}
SCOPE_KEYS = {"type", "agents", "teams"}
SCOPE_TYPES = {"", "all", "team", "agents"}

MODEL_TOP_KEYS = {
    "model",
    "default_max_output_tokens",
    "default_reasoning_effort",
    "providers",
    "models",
}
PROVIDER_KEYS = {"name", "protocol", "base_url", "api_key", "headers", "discovery"}
DISCOVERY_KEYS = {
    "enabled",
    "models_url",
    "timeout_ms",
    "cache_ttl_seconds",
    "on_error",
    "include",
    "exclude",
    "require_tool_call",
    "min_input_tokens",
    "max_models",
    "name_prefix",
    "defaults",
    "overrides",
}
MODEL_KEYS = {
    "id",
    "name",
    "provider",
    "protocol",
    "base_url",
    "models_url",
    "api_key",
    "headers",
    "maxAllowedSize",
    "maxInputTokens",
    "maxOutputTokens",
    "max_tokens",
    "stream",
    "temperature",
    "top_p",
    "top_k",
    "repetition_penalty",
    "onlyReasoning",
    "reasoning",
    "supportsImages",
    "supportsAudio",
    "supportsVideo",
    "supportsDocuments",
    "supportsReasoning",
    "reasoning_efforts",
    "supportsToolCall",
    "supportsTemperature",
    "supportsTopP",
    "supportsTopK",
    "supportsRepetitionPenalty",
    "supportsStructuredOutput",
    "fallback",
    "cooldown_seconds",
    "prompt_cache",
    "provider_ref",
}
REASONING_KEYS = {"type", "effort", "summary", "budget_tokens"}

TOP_RE = re.compile(r"^([A-Za-z0-9_.\-]+):(.*)$")
EMPTY_RE = re.compile(r"^(\s*)([A-Za-z0-9_.\-]+):\s*(\"\"|''|\[\]|\{\}|0)\s*$")


def read(path):
    with open(path, encoding="utf-8", errors="replace") as f:
        return f.read()


def frontmatter(text):
    text = text.replace("\r\n", "\n")
    if not text.startswith("---\n"):
        return ""
    end = text.find("\n---", 4)
    if end < 0:
        return ""
    return text[4:end]


def unquote(value):
    if len(value) >= 2 and value[0] == value[-1] and value[0] in "\"'":
        return value[1:-1]
    return value


def blocks(block):
    """Map top-level key -> its lines (first line included)."""
    out = {}
    cur = None
    for line in block.split("\n"):
        m = TOP_RE.match(line)
        if m:
            cur = m.group(1)
            out[cur] = [line]
        elif cur is not None and line.startswith((" ", "\t")):
            out[cur].append(line)
    return out


def scalar(lines):
    m = TOP_RE.match(lines[0])
    return unquote(m.group(2).strip()) if m else ""


def list_items(lines):
    values = []
    for line in lines[1:]:
        s = line.strip()
        if s.startswith("- "):
            values.append(unquote(s[2:].strip()))
    return values


def children(lines):
    """De-indent the body under a key and parse it as its own block."""
    rest = [line for line in lines[1:] if line.strip()]
    indent = min((len(line) - len(line.lstrip(" ")) for line in rest), default=0)
    return blocks("\n".join(line[indent:] for line in rest))


def rel(root, path):
    return os.path.relpath(path, root)


def agent_files(root):
    out = {}
    base = os.path.join(root, ".agents", "agents")
    if not os.path.isdir(base):
        return out
    for name in sorted(os.listdir(base)):
        path = os.path.join(base, name, "AGENT.md")
        if os.path.isfile(path):
            out[name] = path
    return out


def rule_files(root):
    out = []
    dirs = [os.path.join(root, ".agents", "rules")]
    base = os.path.join(root, ".agents", "agents")
    if os.path.isdir(base):
        for name in sorted(os.listdir(base)):
            dirs.append(os.path.join(base, name, "rules"))
    for d in dirs:
        if not os.path.isdir(d):
            continue
        for name in sorted(os.listdir(d)):
            if name.endswith(".md"):
                out.append(os.path.join(d, name))
    return out


def team_ids(root):
    out = set()
    base = os.path.join(root, ".agents", "teams")
    if not os.path.isdir(base):
        return out
    for name in sorted(os.listdir(base)):
        if name.endswith((".yml", ".yaml")):
            out.add(name.rsplit(".", 1)[0])
    return out


def main(root):
    root = os.path.abspath(root)
    if not os.path.isdir(os.path.join(root, ".agents")):
        print("no .agents directory under: %s" % root, file=sys.stderr)
        return 1

    agents = agent_files(root)
    rules = {}
    found = {}  # section -> [lines]

    def emit(section, line):
        found.setdefault(section, []).append(line)

    for path in rule_files(root):
        fm = frontmatter(read(path))
        top = blocks(fm) if fm else {}
        rid = scalar(top["id"]) if "id" in top else os.path.splitext(os.path.basename(path))[0]
        if rid in rules:
            emit("rule frontmatter", "%s: duplicate rule id %r (also in %s)" % (rel(root, path), rid, rules[rid]))
        else:
            rules[rid] = rel(root, path)

        for key in sorted(set(top) - RULE_KEYS):
            emit("rule frontmatter", "%s: unknown key %r (rule reads id / scope / paths)" % (rel(root, path), key))
        if "scope" in top:
            scope = children(top["scope"])
            for key in sorted(set(scope) - SCOPE_KEYS):
                emit("rule frontmatter", "%s: unknown key 'scope.%s'" % (rel(root, path), key))
            kind = scalar(scope["type"]) if "type" in scope else ""
            if kind not in SCOPE_TYPES:
                emit(
                    "rule frontmatter",
                    "%s: scope.type %r is not all/team/agents — ruleVisible returns false and no agent sees it"
                    % (rel(root, path), kind),
                )
            elif kind == "agents":
                names = list_items(scope["agents"]) if "agents" in scope else []
                if not names:
                    emit("rule frontmatter", "%s: scope.type=agents but 'agents' is empty — never applies" % rel(root, path))
                for name in names:
                    if name not in agents and name not in BUILTIN_AGENTS:
                        emit("rule frontmatter", "%s: scope.agents names unknown agent %r" % (rel(root, path), name))
            elif kind == "team":
                names = list_items(scope["teams"]) if "teams" in scope else []
                teams = team_ids(root) | BUILTIN_TEAMS
                if not names:
                    emit("rule frontmatter", "%s: scope.type=team but 'teams' is empty — never applies" % rel(root, path))
                for name in names:
                    if name not in teams:
                        emit("rule frontmatter", "%s: scope.teams names unknown team %r" % (rel(root, path), name))

    listed_rules = set()
    listed_skills = set()
    empty = {}
    for name, path in agents.items():
        fm = frontmatter(read(path))
        top = blocks(fm) if fm else {}
        refs = list_items(top["rules"]) if "rules" in top else []
        for ref in refs:
            listed_rules.add(ref)
            if ref not in rules:
                emit("references", "%s: rules: lists unknown rule %r" % (rel(root, path), ref))
        skills = list_items(top["skills"]) if "skills" in top else []
        for ref in skills:
            listed_skills.add(ref)
        parent = ""
        for line in fm.split("\n"):
            m = EMPTY_RE.match(line)
            if not m:
                m0 = TOP_RE.match(line)
                if m0 and not line[:1].isspace():
                    parent = m0.group(1)
                continue
            key = m.group(2)
            label = key if not line[:1].isspace() else ("%s.%s" % (parent, key) if parent else key)
            empty.setdefault(label, []).append(rel(root, path))

    for label in sorted(empty):
        files = empty[label]
        sample = ", ".join(files[:3]) + (", ..." if len(files) > 3 else "")
        emit("empty values", "%s = empty/zero in %d file(s): %s" % (label, len(files), sample))

    for rid, where in sorted(rules.items()):
        if rid and rid not in listed_rules:
            emit("references", "%s (%s): no agent's rules: lists this rule — never injected" % (rid, where))

    skills_dir = os.path.join(root, ".agents", "skills")
    workspace_skills = set()
    if os.path.isdir(skills_dir):
        for name in sorted(os.listdir(skills_dir)):
            path = os.path.join(skills_dir, name)
            if not os.path.isdir(path):
                continue
            workspace_skills.add(name)
            if not os.path.isfile(os.path.join(path, "SKILL.md")):
                emit("skills", "skills/%s: no SKILL.md in this directory" % name)
            elif name not in BUILTIN_SKILLS and name not in listed_skills:
                emit("skills", "skills/%s: no agent's skills: lists this skill — candidate unused" % name)
    for name in sorted(listed_skills):
        if name not in workspace_skills and name not in BUILTIN_SKILLS:
            emit("skills", "agent skills: names missing skill %r" % name)

    base = os.path.join(root, ".agents", "agents")
    if os.path.isdir(base):
        for name in sorted(os.listdir(base)):
            path = os.path.join(base, name)
            if os.path.isdir(path) and not os.path.isfile(os.path.join(path, "AGENT.md")):
                if name in BUILTIN_AGENTS:
                    continue
                emit("directories", "agents/%s: directory without AGENT.md — orphan" % name)

    teams = team_ids(root)
    team_dir = os.path.join(root, ".agents", "teams")
    if os.path.isdir(team_dir):
        for name in sorted(os.listdir(team_dir)):
            path = os.path.join(team_dir, name)
            if os.path.isdir(path) and name not in teams:
                if name in BUILTIN_TEAMS:
                    continue
                emit("directories", "teams/%s: directory without %s.yml — orphan" % (name, name))

    used_agents = set()
    if os.path.isdir(team_dir):
        for name in sorted(os.listdir(team_dir)):
            if not name.endswith((".yml", ".yaml")):
                continue
            text = read(os.path.join(team_dir, name))
            used_agents.update(re.findall(r"(?m)^\s+agent:\s*[\"']?([A-Za-z0-9_.\-]+)", text))
    for name in sorted(agents):
        if name not in used_agents:
            emit("references", "agents/%s: no team call lists this agent" % name)

    flows_dir = os.path.join(root, ".agents", "flows")
    if os.path.isdir(flows_dir):
        flow_text = "\n".join(
            read(os.path.join(flows_dir, n)) for n in sorted(os.listdir(flows_dir)) if n.endswith((".yml", ".yaml"))
        )
        entry = re.findall(r"(?m)^entry:\s*[\"']?([A-Za-z0-9_.\-]+)", flow_text)
        bound = set(re.findall(r"(?m)^\s+team:\s*[\"']?([A-Za-z0-9_.\-]+)", flow_text)) | set(entry)
        for tid in sorted(teams - bound):
            emit("references", "teams/%s.yml: no flow binds this team — candidate unused" % tid)

    models_path = os.path.join(root, ".agents", "models.json")
    if os.path.isfile(models_path):
        try:
            models = json.loads(read(models_path))
        except ValueError as err:
            emit("models.json", "models.json: not valid JSON (%s)" % err)
            models = {}
        if isinstance(models, dict):
            for key in sorted(set(models) - MODEL_TOP_KEYS):
                emit("models.json", "models.json: unknown top key %r" % key)
            grouped = {}

            def note_unknown(where, key, who):
                grouped.setdefault((where, key), []).append(who)

            for i, provider in enumerate(models.get("providers") or []):
                if not isinstance(provider, dict):
                    continue
                who = "providers[%d] %s" % (i, provider.get("name") or "?")
                for key in sorted(set(provider) - PROVIDER_KEYS):
                    note_unknown("providers[]", key, who)
                discovery = provider.get("discovery")
                if isinstance(discovery, dict):
                    for key in sorted(set(discovery) - DISCOVERY_KEYS):
                        note_unknown("providers[].discovery", key, who)
                url = provider.get("base_url")
                if isinstance(url, str) and url.rstrip("/").endswith("/chat/completions"):
                    emit("models.json", "%s.base_url ends with /chat/completions — field is the API root" % who)
            for i, model in enumerate(models.get("models") or []):
                if not isinstance(model, dict):
                    continue
                who = "models[%d] %s" % (i, model.get("name") or model.get("id") or "?")
                for key in sorted(set(model) - MODEL_KEYS):
                    note_unknown("models[]", key, who)
                reasoning = model.get("reasoning")
                if isinstance(reasoning, dict):
                    for key in sorted(set(reasoning) - REASONING_KEYS):
                        note_unknown("models[].reasoning", key, who)
                url = model.get("base_url")
                if isinstance(url, str) and url.rstrip("/").endswith("/chat/completions"):
                    emit("models.json", "%s.base_url ends with /chat/completions — field is the API root" % who)
            for (where, key), who in sorted(grouped.items()):
                sample = ", ".join(who[:3]) + (", ..." if len(who) > 3 else "")
                emit(
                    "models.json",
                    "models.json %s: unknown key %r in %d entr(ies): %s" % (where, key, len(who), sample),
                )

    if not found:
        print("no candidates: rule frontmatter, references, directories and models.json keys all check out")
        return 0

    for section in ("rule frontmatter", "references", "skills", "directories", "models.json", "empty values"):
        lines = found.get(section)
        if not lines:
            continue
        print("== %s (%d candidates) ==" % (section, len(lines)))
        for line in lines:
            print("  " + line)
        print()
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1] if len(sys.argv) > 1 else "."))
