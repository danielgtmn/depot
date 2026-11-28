# Backends

| Package | Stores in | ContentType, Metadata, ETag | Presigned URLs |
|---|---|---|---|
| `local` | a local directory | checked, not kept | no |
| `s3` | an S3 bucket | kept (ETag from the service) | yes |
| `sftp` | any SFTP server (OpenSSH, NAS, hosted storage) | checked, not kept | no |

## local

```go
store, err := local.New("/mnt/usb/backups")
defer store.Close()
```

- The directory must exist. A missing directory (an unmounted disk) is an error, not a reason to create one somewhere else.
- Blobs are plain files: `a/b/c` is the file `a/b/c` below the directory. All access goes through `os.Root`, so even symbolic links cannot lead outside.
- Put writes a temporary file (`.depot-tmp-…`) next to the target, syncs it to disk and renames it into place. A crash can leave such a temporary file behind; List ignores them, and `RemoveTemp` deletes old ones (see [Temporary files](#temporary-files)).
- PutNew needs hard links. FAT and exFAT disks have none: format a backup disk with ext4, APFS or NTFS to use locks on it.
- A name cannot be a blob and a directory at the same time: `a` and `a/b` cannot both exist. On case-insensitive file systems (macOS, Windows) `A` and `a` are the same blob.

## s3

```go
store, err := s3.New(s3.Config{
	Endpoint:        "https://s3.example.com", // empty for Amazon S3
	Region:          "eu-central-1",
	Bucket:          "my-backups",
	AccessKeyID:     os.Getenv("S3_ACCESS_KEY"),
	SecretAccessKey: os.Getenv("S3_SECRET_KEY"),
})
```

Any service that speaks the S3 API works. Settings for some of them (from their documentation; only MinIO runs in depot's CI):

| Provider | Endpoint | Region | PathStyle |
|---|---|---|---|
| Amazon S3 | empty (`https://s3.<region>.amazonaws.com`) | e.g. `eu-central-1` | no |
| Cloudflare R2 | `https://<account-id>.r2.cloudflarestorage.com` | `auto` | no |
| Backblaze B2 | `https://s3.<region>.backblazeb2.com` | e.g. `eu-central-003` | no |
| Hetzner Object Storage | `https://<location>.your-objectstorage.com` | the location, e.g. `fsn1` | no |
| MinIO, Garage, Ceph RGW (self-hosted) | your server, e.g. `http://localhost:9000` | as configured (often `us-east-1`) | usually yes |
| others | the provider's S3 endpoint | as documented | as documented |

- `New` does not contact the service. Wrong credentials or a missing bucket show on the first call (as `*s3.Error` with the service's code, such as `AccessDenied` or `NoSuchBucket`).
- `Prefix` puts every name below `<Prefix>/`, so several apps can share a bucket. Give the credentials access to that prefix only, where the provider allows it.
- Blobs up to `PartSize` (default 16 MiB) go in one request, larger ones as a multipart upload, which only becomes visible when complete. Up to `Concurrency` parts (default 4) are uploaded at the same time, and each one in flight is held in memory: a large Put uses up to `Concurrency` × `PartSize` bytes (64 MiB by default), a smaller one up to `PartSize`. Lower `Concurrency` (1 sends one part after another) or `PartSize` where memory is tight. If a part fails for good, the other parts are canceled, the source is no longer read and the upload is aborted. With `depot.UnknownSize` a blob can have at most 10000 parts (about 160 GB at the default part size): pass the size for larger blobs. A failed upload is aborted, so no parts are left to pay for. Set a lifecycle rule "abort incomplete multipart uploads after 1 day" on the bucket anyway, for uploads cut off by a crash.
- Server errors (5xx), throttling and network errors are retried up to `MaxAttempts` (default 5) with exponential backoff, honouring `Retry-After` and the context.
- `PutNew` sends `If-None-Match: *`. AWS supports it since 2024, and MinIO does (tested in CI); for other services it is not verified. A service that ignores the header overwrites instead. Before relying on PutNew for locks with a provider, run the live tests against it (see [[Development|Development]]); they include concurrent PutNew racers.
- If the response to a PutNew is lost and the retry is refused because the name is taken, the store checks with one HEAD whether the blob there has the ETag of the bytes it sent (their MD5, or the multipart ETag computed from the parts' MD5s). If so, the first attempt stored it and PutNew succeeds; otherwise it returns `ErrExists`. The same check covers a retried multipart completion that finds its upload already completed. A different writer that stored exactly the same bytes in between looks the same, so lock blobs should still hold an owner id. Objects whose ETag is not an MD5 (some kinds of server-side encryption) never match, and such a retry reports `ErrExists` as before.
- `Stat` returns ContentType, Metadata and ETag. Stat of a name in a missing bucket also reports `ErrNotFound` (a HEAD response has no body to tell them apart); Get reports `NoSuchBucket`.
- Bucket names with dots need `PathStyle` over https, since the TLS certificate does not cover `a.b.host`.

### Presigned URLs

The S3 store implements `depot.Presigner`: a URL lets someone without credentials download or upload one blob for up to seven days.

```go
if p, ok := store.(depot.Presigner); ok {
	url, err := p.PresignGet(ctx, "exports/42.zip", 15*time.Minute)
}
```

For `PresignPut` with a ContentType, the uploader must send exactly that `Content-Type` header. Metadata cannot be presigned. Anyone holding the URL can use it until it expires, so treat it like a password.

### Deleting many blobs

`depot.DeleteMany(ctx, store, names)` deletes many blobs at once. The S3 store implements `depot.BatchDeleter` with `DeleteObjects`, 1000 names per request; other backends get one `Delete` per name. Missing names are not an error, and every name is checked before anything is deleted. If the service refuses some names (for example `AccessDenied`), the others are deleted and the error is an `*s3.DeleteError` that lists the refused names; deleting them again is safe.

```go
err := depot.DeleteMany(ctx, store, oldChunks)
var de *s3.DeleteError
if errors.As(err, &de) {
	for _, f := range de.Failed {
		log.Printf("not deleted: %s (%s)", f.Name, f.Code)
	}
}
```
## sftp

```go
store, err := sftp.New(ctx, sftp.Config{
	Addr:       "backup.example.com:22",
	User:       "backup",
	PrivateKey: key, // PEM; or Password
	HostKeys:   []string{"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAA…"},
	Root:       "backups/app", // must exist
})
defer store.Close()
```

- **The host key is required.** There is no "accept any key" option. Only the key types in `HostKeys` are offered in the handshake, so the server presents one you know. Lines from `known_hosts` or `ssh-keyscan` (with the host in front) work as they are.
- depot has its own small SFTP version 3 client on `golang.org/x/crypto/ssh`. `New` connects and checks that `Root` is a directory; a broken connection is replaced on the next call. Reads and writes keep many requests in flight, so latency matters less.
- `Sessions` (default 4, at most 64) is the number of SFTP sessions on the one SSH connection; each operation takes the least busy one, so the server works on several at once (OpenSSH runs a process per session). If the server allows fewer sessions per connection (OpenSSH's `MaxSessions` is 10 by default), the store uses as many as it gets. When the connection breaks, the next call opens a new one with all its sessions.
- Put writes `.depot-tmp-…` next to the target and renames it into place. With the `posix-rename@openssh.com` extension (OpenSSH and most servers built on it) the rename replaces the old file atomically. Servers without it get remove-then-rename: never half a file, but for a moment no file.
- PutNew must never replace an existing file, so that exactly one of several racers wins. The SFTP version 3 rename is specified to refuse an existing target, but nothing enforces it: a server that implements it with POSIX `rename(2)` overwrites. So where the server offers the `hardlink@openssh.com` extension (OpenSSH does), PutNew links the temporary file to the target, which fails on any server if the target exists, and then removes the temporary name. Without the extension, or on a server file system without hard links, PutNew falls back to the plain rename. If you rely on PutNew for locks with a server that does not offer `hardlink@openssh.com`, run the live tests against it first (see [[Development|Development]]): they include concurrent PutNew racers.
- As with `local`: `a` and `a/b` cannot both exist, ContentType and Metadata are checked and dropped, Delete removes directories that became empty (up to `Root`). Temporary files from a crashed Put stay behind; List ignores them, and `RemoveTemp` deletes old ones (see [Temporary files](#temporary-files)).

### Setting up access

- Give each app its own account, limited to its own directory (a chroot, a NAS share or a provider's sub-account), so a leaked credential reaches only that directory. Prefer keys to passwords.
- Get the host keys and **check them** before trusting them:

  ```sh
  ssh-keyscan -p 22 backup.example.com 2>/dev/null                    # the lines for HostKeys
  ssh-keyscan -p 22 backup.example.com 2>/dev/null | ssh-keygen -lf -  # their fingerprints
  ```

  Compare the SHA256 fingerprints with ones you got another way: from the server itself (`ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub`) or from the provider's documentation. Then put the lines into `HostKeys` (all of them is fine).
- Hosted storage often uses another port, for example port 23 on a Hetzner Storage Box. Check the provider's documentation.

## Temporary files

`local` and `sftp` write each blob to a temporary file (`.depot-tmp-…`) next to the target and rename it into place. A Put cut off by a crash or a killed process leaves its temporary file behind. List ignores these files, but they take space. Both stores implement `depot.TempCleaner`; call it from time to time, for example from a retention job:

```go
if tc, ok := store.(depot.TempCleaner); ok {
	n, err := tc.RemoveTemp(ctx, 24*time.Hour)
}
```

`RemoveTemp` walks the whole store and deletes only temporary files last modified more than the given age ago, plus directories that this leaves empty. A running Put has a temporary file too: choose an age well above your longest Put (on `sftp` also above any clock difference to the server). A temporary file removed under a running Put makes that Put fail, without losing data. `s3` has no temporary files: failed multipart uploads are aborted, and a bucket lifecycle rule covers crashes.
