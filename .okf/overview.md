---
type: Library
title: depot
description: A Go library that stores named blobs behind one small Store interface, with local, S3, SFTP and Azure Blob backends.
resource: https://github.com/ownlabs-dev/depot
tags: [overview, go, storage]
generated: { by: claude-code/claude-opus-5-5, at: 2026-12-03T12:00:00Z }
stale_after: 2027-05-28
sources:
  - id: agents
    resource: /AGENTS.md
    title: AGENTS.md (repository root)
    author: human:danielgtmn
  - id: rel
    resource: https://github.com/ownlabs-dev/depot/releases/tag/v0.2.0
    title: "Release v0.2.0"
---

# What it is

depot moves bytes in and out by name. It is a **transport layer, nothing more**.[^agents] Its first user is ownpanel (`internal/backup`) for offsite backups. Encryption, backup format, dedup and retention live there, not here. See [scope](/decisions/transport-only-scope.md).

Module `github.com/ownlabs-dev/depot`, Go 1.26, Apache-2.0. Released versions: `v0.1.0`, `v0.2.0`.[^rel]

# Layout

| Path | Role |
|------|------|
| `depot.go` | [Store](/api/store.md), `Info`, `PutOptions`, [errors](/api/errors.md), [optional interfaces](/api/optional-capabilities.md) |
| `name.go` | [Name rules](/api/names.md): `ValidName`, `ValidPrefix`, `CheckPutOptions` |
| `batch.go` | `BatchDeleter`, `DeleteMany` |
| `internal/blobio/` | Reader helpers: `Exact` (size check), `WithContext`, `Range` |
| `local/` `s3/` `sftp/` `azblob/` | [Backends](/backends/) |
| `storetest/` | [Conformance suite](/testing/storetest.md) |
| `wiki/` | User docs, synced to the GitHub wiki |
| `scripts/` | `commit-type.sh`, `test-services.sh` |

Dependencies point one way: every backend imports the root package and `internal/blobio`, and the root imports no backend.[^agents] See [package layout](/decisions/package-layout.md).

[^agents]: AGENTS.md (repository root)
[^rel]: Release v0.2.0
