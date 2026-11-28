---
type: Playbook
title: Test commands
description: How to run depot's tests, service-backed conformance runs, fuzzing, lint and live tests against real providers.
tags: [testing, development]
generated: { by: claude-code/claude-opus-5-5, at: 2026-11-28T20:19:05Z }
sources:
  - id: agents
    resource: /AGENTS.md
    title: AGENTS.md
    author: human:danielgtmn
  - id: wiki-dev
    resource: /wiki/Development.md
    title: wiki/Development.md
    author: human:danielgtmn
  - id: makefile
    resource: /Makefile
    title: Makefile
---

# Commands

| Command | What it does |
|---------|--------------|
| `make test` | `go vet` + `go test -race`; service-backed suites skip |
| `make test-services` | Starts MinIO, an SFTP server and Azurite (`scripts/test-services.sh`), runs everything, stops them. What CI runs. |
| `make fuzz` | Every fuzz target (`FuzzValidName`, `FuzzPacket`) for `FUZZTIME` (default 1m) |
| `make lint` | shellcheck, the commit-type script test, actionlint |

[^makefile]

The race detector is always on.

# Live tests

Behind the `live` build tag, credentials from `DEPOT_LIVE_*` environment variables:[^wiki-dev]

```sh
go test -tags live -run Live -v ./s3/ ./sftp/ ./azblob/
```

They write below a random prefix and delete it afterwards, and include concurrent PutNew racers, so run them before relying on PutNew locks with a new provider.

# Done means tested

Every change comes with tests; run the conformance suite against every backend the change touches. API changes are also tried in ownpanel (via `replace`) with a backup and restore.[^agents]

[^agents]: AGENTS.md
[^wiki-dev]: wiki/Development.md
[^makefile]: Makefile
