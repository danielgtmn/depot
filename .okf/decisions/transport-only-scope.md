---
type: Decision
title: Transport only
description: depot only stores and moves named blobs; encryption, backup formats, scheduling, permissions and upload checks belong to the apps.
tags: [decision, scope]
generated: { by: claude-code/claude-opus-5-5, at: 2026-11-28T20:19:05Z }
sources:
  - id: agents
    resource: /AGENTS.md
    title: AGENTS.md
    author: human:danielgtmn
  - id: notes
    resource: "maintainer project notes (Hindsight memory, as of 2026-11-28); not published"
    title: Maintainer project notes
    author: process:hindsight
    last_modified: 2026-11-28
---

# Decision

Out of scope: encryption, backup formats, scheduling, permissions, upload checks (size limits, MIME types).[^agents]

# Rationale

Keeps depot a small, reusable blob primitive instead of growing into a backup framework. Its first user, ownpanel, keeps snapshots, manifests, dedup, encryption and retention in its own `internal/backup`; other uses (mailbox export, app data backups) are expected later.[^notes]

# Consequence

Feature requests in those areas go to the app. API changes are tried in ownpanel (via a `replace` directive, backup and restore) before release.

[^agents]: AGENTS.md
[^notes]: Maintainer project notes
