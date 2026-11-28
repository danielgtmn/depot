---
type: Convention
title: Errors
description: depot's sentinel errors, how backends wrap them, and the rule that errors never carry credentials.
tags: [api, errors, security]
generated: { by: claude-code/claude-opus-5-5, at: 2026-11-28T20:19:05Z }
sources:
  - id: depot-go
    resource: /depot.go
    title: depot.go
  - id: wiki-security
    resource: /wiki/Security.md
    title: wiki/Security.md
    author: human:danielgtmn
  - id: local-go
    resource: /local/local.go
    title: "local/local.go"
---

# Sentinels

| Error | When |
|-------|------|
| `ErrNotFound` | Get, GetRange, Stat of a missing name |
| `ErrExists` | PutNew on a taken name |
| `ErrInvalidName` | Name or prefix fails [the rules](/api/names.md) |
| `ErrInvalidOptions` | PutOptions fail `CheckPutOptions` |
| `ErrSize` | The reader delivered a different byte count than `size` |

[^depot-go]

# Wrapping

Backends wrap with `%w` and add the operation and name, so `errors.Is` works across backends, e.g. `fmt.Errorf("local: write %q: %w", name, err)`.[^local-go]

# No secrets

Errors and logs carry the name and the server's message, never keys, passwords or signed URLs. Config types redact secrets in `String()`/`GoString()`. An Azure SAS token is removed from URLs in errors.[^wiki-security]

[^depot-go]: depot.go
[^wiki-security]: wiki/Security.md
[^local-go]: local/local.go
