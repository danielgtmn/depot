---
type: Design Pattern
title: Optional capabilities
description: Backend extras (presigned URLs, temp cleanup, batch delete) live in small interfaces found by type assertion, not in Store.
tags: [api, design]
generated: { by: claude-code/claude-opus-5-5, at: 2026-11-28T20:19:05Z }
sources:
  - id: depot-go
    resource: /depot.go
    title: depot.go
  - id: batch-go
    resource: /batch.go
    title: batch.go
  - id: wiki-backends
    resource: /wiki/Backends.md
    title: "wiki/Backends.md"
    author: human:danielgtmn
---

# Overview

The core [Store](/api/store.md) stays small; extras are discovered with a type assertion.[^wiki-backends]

| Interface | Methods | Implemented by |
|-----------|---------|----------------|
| `Presigner` | `PresignGet`, `PresignPut` (time-limited URLs, max 7 days) | [s3](/backends/s3.md), [azblob](/backends/azblob.md) (Shared Key only, not SAS) |
| `TempCleaner` | `RemoveTemp(ctx, age)`: delete stale `.depot-` temp files from crashed Puts | [local](/backends/local.md), [sftp](/backends/sftp.md) |
| `BatchDeleter` | `DeleteMany(ctx, names)` | [s3](/backends/s3.md); used through `depot.DeleteMany`, which falls back to `Delete`[^batch-go] |

# Examples

```go
if p, ok := store.(depot.Presigner); ok {
    url, err := p.PresignGet(ctx, "backups/2026-11-28.tar", 15*time.Minute)
    _ = url; _ = err
}
```

[^depot-go]: depot.go
[^batch-go]: batch.go
[^wiki-backends]: wiki/Backends.md
