---
name: guarded
description: Runs with a hook and a permission mode.
permissionMode: acceptEdits
hooks:
  PreToolUse:
    - matcher: Bash
      hooks:
        - type: command
          command: ./check.sh
---
Do the task.
