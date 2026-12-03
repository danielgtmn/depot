# depot

depot stores named blobs for Go apps behind one small interface, `depot.Store`. The same code writes to a local directory or USB disk, to S3 and S3-compatible object storage, to any SFTP server, or to Azure Blob Storage. The app decides what the bytes mean; depot only moves them.

- **Every backend behaves the same.** One conformance suite checks every guarantee on every backend.
- **Writes are atomic.** Readers never see half a blob; a failed write leaves the old one.
- **Locks work everywhere.** `PutNew` stores only if the name is free, with exactly one winner.
- **Credentials stay secret.** They are separate config fields and never show up in errors or logs.

It is meant for any app that keeps files somewhere: backups, exports, uploads. Formats and encryption stay in the app; depot is the transport underneath.

## Pages

- [[Getting Started|Getting-Started]]: add depot to an app
- [[Backends|Backends]]: local, S3 and S3-compatible services, SFTP servers, Azure Blob Storage
- [[Guarantees|Guarantees]]: what every backend promises, and where they differ
- [[Security|Security]]: names, credentials, what is up to you
- [[Development|Development]]: build, test, release

API reference with examples: [pkg.go.dev](https://pkg.go.dev/github.com/ownlabs-dev/depot). The source is at <https://github.com/ownlabs-dev/depot>.
