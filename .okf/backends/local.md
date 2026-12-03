---
type: Storage Backend
title: local
description: Stores blobs as plain files below an existing directory, confined with os.Root, written via temp file + rename.
resource: https://github.com/ownlabs-dev/depot/tree/main/local
tags: [backend, filesystem]
generated: { by: claude-code/claude-opus-5-5, at: 2026-12-03T12:00:00Z }
sources:
  - id: local-go
    resource: /local/local.go
    title: local/local.go
  - id: wiki-backends
    resource: /wiki/Backends.md
    title: wiki/Backends.md
    author: human:danielgtmn
  - id: pr25
    resource: https://github.com/ownlabs-dev/depot/pull/25
    title: "PR #25: fix(local): retry on concurrent folder deletion"
---

# Behaviour

* The directory must exist; a missing one (unmounted disk) is an error, never created.
* All access goes through `os.Root`, so even symlinks cannot lead outside.[^local-go]
* **Put**: write `.depot-tmp-…` next to the target, sync, rename into place.
* **PutNew**: hard link the temp file to the target (fails if it exists). Needs hard links, so no FAT/exFAT.[^wiki-backends]
* **Delete** removes directories that become empty.
* Implements `TempCleaner` ([optional capabilities](/api/optional-capabilities.md)).
* `a` and `a/b` cannot both exist; on case-insensitive file systems `A` and `a` are one blob.

# History

Deleting the last blob of a folder while another call writes into it used to fail. The store now retries (bounded) on the errors macOS and Windows report for this, and the `ConcurrentPutDeleteInFolder` subtest guards it on every backend.[^pr25]

[^local-go]: local/local.go
[^wiki-backends]: wiki/Backends.md
[^pr25]: PR #25
