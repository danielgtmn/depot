---
type: Validation Rule
title: Name and PutOptions rules
description: The strict, shared rules for blob names, list prefixes and PutOptions that every method checks before any I/O.
resource: https://github.com/ownlabs-dev/depot/blob/main/name.go
tags: [api, validation, security]
generated: { by: claude-code/claude-opus-5-5, at: 2026-12-03T12:00:00Z }
sources:
  - id: name-go
    resource: /name.go
    title: name.go
  - id: agents
    resource: /AGENTS.md
    title: "AGENTS.md"
    author: human:danielgtmn
---

# Names

* One or more `/`-joined segments of `A-Z a-z 0-9 . _ -`.
* A segment is not empty, not `.` or `..`, does not end in `.` (since v0.2.0), does not start with `.depot-` (`ReservedPrefix`, marks temp files), and is at most `MaxSegmentLength` = 255 bytes.
* No leading or trailing `/`, no `//`, no spaces; at most `MaxNameLength` = 768 bytes.
* `ValidPrefix` (for List) also accepts a cut-short last segment.
* Store prefixes (s3) and root directories (sftp) are at most `MaxPrefixLength` = 255 bytes.[^name-go]

Why 768/255: see [name length limits](/decisions/name-length-limits.md).

**Never loosen these rules.** Names stored today must stay valid, and file backends rely on them (no `..`, no `.depot-` segments).[^agents]

Invalid-name errors quote at most 32 bytes of the name (reduced from 64 after `FuzzValidName` found too much input quoted).

# PutOptions (CheckPutOptions)

| Field | Rule |
|-------|------|
| `ContentType` | Printable ASCII, max 256 |
| `Metadata` keys | `a-z 0-9 -`, max 64 |
| `Metadata` values | Printable ASCII, no leading/trailing space |
| Total | Keys + values at most 2 KiB |

Every backend calls `CheckPutOptions`, even local and sftp, which drop the options.

[^name-go]: name.go
[^agents]: AGENTS.md
