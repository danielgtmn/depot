---
type: Storage Backend
title: sftp
description: Any SFTP server through depot's own SFTP v3 client on golang.org/x/crypto/ssh, with mandatory host-key checks.
resource: https://github.com/ownlabs-dev/depot/tree/main/sftp
tags: [backend, sftp, ssh]
generated: { by: claude-code/claude-opus-5-5, at: 2026-12-03T12:00:00Z }
sources:
  - id: commit-sftp
    resource: https://github.com/ownlabs-dev/depot/commit/55dd6e9
    title: "feat(sftp): add the SFTP backend"
  - id: wiki-backends
    resource: /wiki/Backends.md
    title: wiki/Backends.md
    author: human:danielgtmn
  - id: commit-root
    resource: https://github.com/ownlabs-dev/depot/commit/6c46618
    title: "fix(sftp): reject a Root longer than depot.MaxPrefixLength"
---

# Behaviour

* Own SFTP v3 client (`packet.go` parsers, `client.go` pipelining, `pool.go` sessions); `pkg/sftp` is not allowed.[^commit-sftp]
* **Host key required**, no "accept any key" option; a mismatch names the fingerprint.
* `Sessions` (default 4, max 64) SFTP sessions on one SSH connection; a broken connection is replaced on the next call.
* **Put**: `.depot-tmp-…` then rename. With `posix-rename@openssh.com` atomic; without it remove-then-rename (never half a file, briefly none).
* **PutNew**: with `hardlink@openssh.com` it links the temp file to the target (fails on any server if it exists); otherwise falls back to plain rename, which some servers implement as overwrite. Run the live tests before relying on locks there.[^wiki-backends]
* `Root` must exist and is at most `MaxPrefixLength` bytes.[^commit-root]
* ContentType/Metadata are checked and dropped. Implements `TempCleaner`.
* Packet parsers read with size limits and are fuzzed (`FuzzPacket`).

[^commit-sftp]: feat(sftp): add the SFTP backend
[^wiki-backends]: wiki/Backends.md
[^commit-root]: fix(sftp): reject a Root longer than depot.MaxPrefixLength
