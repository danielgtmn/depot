---
type: Decision
title: Standard library + golang.org/x/crypto only
description: depot depends only on the Go standard library and golang.org/x/crypto, so the S3, SFTP and Azure clients are hand-written.
tags: [decision, dependencies, security]
generated: { by: claude-code/claude-opus-5-5, at: 2026-11-28T20:19:05Z }
sources:
  - id: agents
    resource: /AGENTS.md
    title: AGENTS.md
    author: human:danielgtmn
  - id: gomod
    resource: /go.mod
    title: go.mod
---

# Decision

Only the standard library and `golang.org/x/crypto` (`golang.org/x/sys` comes in indirectly). CI fails on anything else. No `pkg/sftp`, no AWS SDK; ask before adding a dependency. Apache-2.0, no GPL/AGPL code.[^agents]

# Consequences

* [s3](/backends/s3.md) has its own SigV4 signer, [azblob](/backends/azblob.md) its own Shared Key signer, [sftp](/backends/sftp.md) its own SFTP v3 client.
* Signers are pinned with the providers' published test vectors; never edit expected values.
* Untrusted server input (XML, SFTP packets) is read with size limits and the parsers are fuzzed.

[^agents]: AGENTS.md
[^gomod]: go.mod
