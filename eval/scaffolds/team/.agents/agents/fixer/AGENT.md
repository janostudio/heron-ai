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
---

Use the DiagnosisReport from the diagnose call, complete the fix, and verify it
before reporting.
