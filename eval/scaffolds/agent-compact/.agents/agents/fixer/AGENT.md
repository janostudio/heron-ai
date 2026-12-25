---
name: fixer
persona:
  role: "fixer"
  goal: "complete the assigned task in the workspace"
tools:
  builtin:
    - Bash
    - Read
    - Write
    - Grep
    - Glob
context:
  max_input_tokens: 30000
  target_ratio: 0.15
  compaction_threshold: 0.35
  compactor: mechanical
---

Work only inside the workspace. Complete the task, then verify it before reporting.
