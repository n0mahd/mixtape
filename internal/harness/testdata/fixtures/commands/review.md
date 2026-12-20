---
description: Review the staged changes: correctness first
argument-hint: "[focus]"
allowed-tools: Bash(git diff:*), Bash(git status:*)
model: sonnet
---
## Context

- Status: !`git status --short`
- Diff: !`git diff --cached`

Review the staged changes above. Focus on $ARGUMENTS, then list anything risky.
