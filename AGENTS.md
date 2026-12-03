# AGENTS.md

Guidance for AI coding agents (and people) working on depot. User
documentation lives in [`wiki/`](wiki/) and is copied to the GitHub wiki by
a workflow: edit it there. The package docs are shown on pkg.go.dev.

## What this is

depot stores named blobs behind one small interface (`depot.Store`), with
backends for a local directory, S3 and S3-compatible object storage, SFTP
servers and Azure Blob Storage. It is a transport layer, nothing more. Its first
user is [ownpanel](https://github.com/danielgtmn/ownpanel) (`internal/backup`),
for offsite backups; the backup format, encryption, dedup and retention
live there, not here.

## Layout

```
depot.go               Store, Info, PutOptions, Presigner, the errors
name.go                ValidName, ValidPrefix, CheckPutOptions: the shared rules
internal/blobio/       Exact (size check), WithContext, Range: reader helpers
local/                 the local backend (os.Root, temp file + rename/link)
s3/                    the S3 backend: own SigV4 signer, client with retries, multipart
sftp/                  the SFTP backend: own SFTP v3 client (packet.go parsers, client.go
                       pipelining) on golang.org/x/crypto/ssh
azblob/                the Azure Blob Storage backend: own Shared Key signer and SAS, client
                       with retries, block uploads
storetest/             the conformance suite every backend runs
*_test.go              tests, FuzzValidName, examples (shown on pkg.go.dev)
wiki/                  documentation (synced to the GitHub wiki)
scripts/               commit-type.sh (Conventional Commits check) and its test,
                       test-services.sh (MinIO, an SFTP server and Azurite for the tests)
.okf/                  knowledge bundle (Open Knowledge Format): API, backends,
                       decisions, open gaps, for people and agents
.claude/skills/        the OKF skills (okf, validate, visualize), vendored unchanged
```

## Rules that are easy to break

- **Every guarantee is in `storetest`, and every backend passes it.** A new
  guarantee gets a test there, not in one backend. Backends never skip
  suite tests; a backend that cannot keep a guarantee is not done.
- **Names are checked once, the same way, first.** Every method starts with
  `depot.ValidName` (or `ValidPrefix` for List) and `CheckPutOptions`,
  before any I/O. Never loosen the name rules: names stored today must stay
  valid, and file backends rely on them (no `..`, no `.depot-` segments).
- **Put is atomic; PutNew has one winner.** No backend writes into the
  target name directly: temp file + rename (local, sftp), a single PUT or a
  completed multipart upload (s3). A failed Put leaves the old blob.
- **No credentials in errors, logs or `%v`.** Config types redact secrets in
  `String()`/`GoString()`; errors quote names and server messages, never
  keys, passwords or signed URLs.
- **Dependencies: the standard library and `golang.org/x/crypto` only.** CI
  fails on anything else. No `pkg/sftp`, no AWS SDK; ask before adding one.
- **The SigV4 test vectors are AWS's.** `s3/sigv4_test.go` pins the
  signer with AWS's published examples; never edit the expected values.
  `azblob/sharedkey_test.go` pins the Shared Key signer the same way with
  Microsoft's documented strings-to-sign.
- **Untrusted input has limits.** Server responses (XML, SFTP packets) are
  read with size limits; the parsers are fuzzed.
- **Out of scope:** encryption, backup formats, scheduling, permissions,
  upload checks (size limits, MIME types). Those belong to the apps.
- Pin GitHub Actions to commit SHAs with a version comment. Apache-2.0: no
  GPL/AGPL code.

## Commands

```sh
make test            # go vet + go test -race (s3/sftp suites skip)
make test-services   # the same with MinIO, an SFTP server and Azurite (what CI runs)
make fuzz            # every fuzz target for a minute (FUZZTIME=5m)
make lint            # shellcheck, script tests, actionlint
go test -tags live -run Live ./s3/ ./sftp/ ./azblob/   # real providers, DEPOT_LIVE_* env
```

## Done means tested

Every change comes with tests. Run the conformance suite against every
backend the change touches. For changes to the API, use the new version in
ownpanel (with a `replace` directive) and go through a backup and restore
there. If something could not be tested end to end, say so explicitly.

## Git, pull requests, releases

- `main` is protected: pull requests only, merged with a **merge commit**.
  Required checks: `go`, `lint`, `commits`. CI skips jobs whose files did
  not change.
- **Conventional Commits** for every commit on `main` and every PR title
  (`feat:`, `fix:`, `perf:`, `docs:`, `chore:`, `ci:`, `refactor:`,
  `test:`, `build:`, optional scope and `!`). The `commits` check enforces it.
- Update the wiki (and README where it covers the same) in the same PR as
  the behaviour it describes.
- Keep `.okf/` in step the same way: when a change affects a concept there,
  update it and `log.md` in the same PR, then check the bundle with
  `uv run .claude/skills/validate/scripts/okf_validate.py .okf --strict`.
  The bundle is public: cite code, wiki, commits or issues, nothing internal.
- **Releases are made by hand from `main`:** run the Release workflow
  (`gh workflow run release.yml --ref main`). It tags the next version
  computed from the commits (`fix:` patch, `feat:` minor, `!` major) and
  publishes a GitHub release. Apps then `go get github.com/ownlabs-dev/depot@vX.Y.Z`.
  There is no release branch. A pushed version is permanent (the Go module
  proxy keeps it), so release on purpose, not on every merge.
