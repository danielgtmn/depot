---
type: Decision
title: Package layout
description: The shared API is the root package, each backend its own package, shared helpers in internal/blobio, and no import from root to a backend.
tags: [decision, architecture]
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

* Root package `depot`: `Store`, `Info`, `PutOptions`, errors, name rules, `DeleteMany`.
* One package per backend: `local`, `s3`, `sftp`, `azblob`.
* `internal/blobio`: unexported reader helpers (`Exact`, `WithContext`, `Range`).
* `storetest`: importable conformance suite.[^agents]

Backends import the root package and `internal/blobio`; the root imports no backend.

# Rationale

Backends can be added or changed without the core depending on them, and apps import only the backends they use.[^notes] Backend extras use [optional interfaces](/api/optional-capabilities.md) instead of growing `Store`.

[^agents]: AGENTS.md
[^notes]: Maintainer project notes
