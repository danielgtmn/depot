---
type: Convention
title: Contributing workflow
description: Protected main, pull requests merged with a merge commit, Conventional Commits, SHA-pinned actions and docs updated in the same PR.
tags: [process, git, ci]
generated: { by: claude-code/claude-opus-5-5, at: 2026-11-28T20:19:05Z }
sources:
  - id: agents
    resource: /AGENTS.md
    title: AGENTS.md
    author: human:danielgtmn
---

# Rules

* `main` is protected: pull requests only, merged with a **merge commit**. Required checks: `go`, `lint`, `commits`. CI skips jobs whose files did not change.
* **Conventional Commits** for every commit on `main` and every PR title: `feat`, `fix`, `perf`, `docs`, `chore`, `ci`, `refactor`, `test`, `build`, optional scope (`fix(sftp): …`) and `!`. Enforced by `scripts/commit-type.sh`.
* GitHub Actions pinned to commit SHAs with a version comment.
* Update `wiki/` (and the README where it covers the same) **in the same PR** as the behaviour. `wiki/` is copied to the GitHub wiki by a workflow; edit it in the repo.
* Releases: see [release by hand from main](/decisions/release-from-main.md).[^agents]

[^agents]: AGENTS.md
