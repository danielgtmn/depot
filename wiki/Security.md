# Security

## What depot does

- **Names cannot escape.** Names are strict (`..`, absolute paths, backslashes and other characters are rejected before any I/O), and the local backend works through `os.Root` on top of that, so symbolic links cannot lead outside its directory either.
- **Credentials stay in their config fields.** They are never part of a URL string (except an Azure SAS token, which is a URL query by design and is removed from URLs in errors), and config types redact them when printed with `%v` or logged. Errors carry the name and the server's message, never a key or a password.
- **S3 credentials are never sent.** Requests carry an AWS Signature Version 4 made from them, with a SHA-256 of the body, so the service also detects changed uploads. Presigned URLs carry a signature too, limited to one blob, one method and at most seven days.
- **Azure Shared Keys are never sent.** Requests carry an HMAC-SHA256 signature of the method, headers and resource; unlike S3's, it does not cover the body, so https protects uploads. Presigned URLs are service SAS URLs for one blob, read-only or write-only, valid for at most seven days.
- **Untrusted servers are untrusted.** Responses are read with size limits, and the parsers for them are fuzzed.
- **SFTP host keys are always checked.** The server must present one of the configured keys; there is no option to skip the check. A mismatch is an error naming the key's fingerprint.

## What is up to you

- **Encryption.** depot stores the bytes it gets. For backups on someone else's storage, encrypt in the app first; depot never sees a key.
- **What gets stored.** Size limits, file types and permissions for user uploads belong to the app.
- **Credentials.** Give the store credentials that only reach what it needs: one bucket or prefix, one container (an Azure SAS token for one container instead of the account key), or one SFTP account limited to its own directory.
- **https.** An S3 or Azure `Endpoint` with `http://` sends the data unencrypted. Use it only for a local test server.
