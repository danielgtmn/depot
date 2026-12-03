---
type: Decision
title: Name length limits
description: Names are capped at 768 bytes and prefixes/roots at 255 bytes so every valid name fits under any prefix within S3's 1024-byte key limit.
tags: [decision, names, s3]
generated: { by: claude-code/claude-opus-5-5, at: 2026-12-03T12:00:00Z }
sources:
  - id: commit-limits
    resource: https://github.com/ownlabs-dev/depot/commit/c0c2eb5
    title: "feat: limit names to 768 bytes to leave room for a store prefix"
  - id: notes
    resource: "maintainer project notes (Hindsight memory, as of 2026-11-28); not published"
    title: Maintainer project notes
    author: process:hindsight
    last_modified: 2026-11-28
---

# Decision

`MaxNameLength` = 768, `MaxSegmentLength` = 255, `MaxPrefixLength` = 255 (s3 `Prefix`, sftp `Root`).

# Rationale

"S3 keys are at most 1024 bytes; with MaxNameLength 768 and MaxPrefixLength 255 every valid name fits under any allowed prefix or root directory."[^commit-limits] The first draft allowed 1024-byte names; running the conformance suite against MinIO with a prefix showed they no longer fit.[^notes]

Like every [name rule](/api/names.md), these limits must never be loosened.

[^commit-limits]: feat: limit names to 768 bytes to leave room for a store prefix
[^notes]: Maintainer project notes
