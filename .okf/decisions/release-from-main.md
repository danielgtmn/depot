---
type: Decision
title: Release by hand from main
description: Releases are tagged by a manually triggered workflow on main; the earlier release branch was dropped.
tags: [decision, release, ci]
generated: { by: claude-code/claude-opus-5-5, at: 2026-12-03T12:00:00Z }
sources:
  - id: commit-release
    resource: https://github.com/ownlabs-dev/depot/commit/ec1d230
    title: "ci: release by hand from main instead of a release branch"
  - id: pr4
    resource: https://github.com/ownlabs-dev/depot/pull/4
    title: "PR #4"
  - id: agents
    resource: /AGENTS.md
    title: AGENTS.md
    author: human:danielgtmn
---

# Decision

`gh workflow run release.yml --ref main` tags the next version from the Conventional Commits since the last tag (`fix:` patch, `feat:` minor, `!` major) and publishes a GitHub release. There is no release branch.[^agents]

# Rationale

"A Go module version is just a tag; the release branch only gated when to tag and was always a copy of main."[^commit-release] Introduced in PR #4.[^pr4]

# Consequence

A pushed version is permanent (the Go module proxy keeps it), so release on purpose, not on every merge.

[^commit-release]: ci: release by hand from main instead of a release branch
[^pr4]: PR #4
[^agents]: AGENTS.md
