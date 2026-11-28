# Backends

| Package | Stores in | ContentType, Metadata, ETag | Presigned URLs |
|---|---|---|---|
| `local` | a local directory | checked, not kept | no |
| `s3` | an S3 bucket | kept (ETag from the service) | yes |

## local

```go
store, err := local.New("/mnt/usb/backups")
defer store.Close()
```

- The directory must exist. A missing directory (an unmounted disk) is an error, not a reason to create one somewhere else.
- Blobs are plain files: `a/b/c` is the file `a/b/c` below the directory. All access goes through `os.Root`, so even symbolic links cannot lead outside.
- Put writes a temporary file (`.depot-tmp-…`) next to the target, syncs it to disk and renames it into place. A crash can leave such a temporary file behind; List ignores them, and they can be deleted when no Put is running.
- PutNew needs hard links. FAT and exFAT disks have none: format a backup disk with ext4, APFS or NTFS to use locks on it.
- A name cannot be a blob and a directory at the same time: `a` and `a/b` cannot both exist. On case-insensitive file systems (macOS, Windows) `A` and `a` are the same blob.

## s3

```go
store, err := s3.New(s3.Config{
	Endpoint:        "https://fsn1.your-objectstorage.com",
	Region:          "fsn1",
	Bucket:          "my-backups",
	AccessKeyID:     os.Getenv("S3_ACCESS_KEY"),
	SecretAccessKey: os.Getenv("S3_SECRET_KEY"),
})
```

| Provider | Endpoint | Region | PathStyle |
|---|---|---|---|
| Amazon S3 | empty (`https://s3.<region>.amazonaws.com`) | e.g. `eu-central-1` | no |
| Hetzner Object Storage | `https://fsn1.your-objectstorage.com` (or `nbg1`, `hel1`) | `fsn1` (the location) | no |
| Backblaze B2 | `https://s3.<region>.backblazeb2.com` | e.g. `eu-central-003` | no |
| MinIO | `http://localhost:9000` | `us-east-1` (or as configured) | yes |

- `New` does not contact the service. Wrong credentials or a missing bucket show on the first call (as `*s3.Error` with the service's code, such as `AccessDenied` or `NoSuchBucket`).
- `Prefix` puts every name below `<Prefix>/`, so several apps can share a bucket. Give the credentials access to that prefix only, where the provider allows it.
- Blobs up to `PartSize` (default 16 MiB) go in one request, larger ones as a multipart upload, which only becomes visible when complete. Parts are uploaded one after another; each running Put holds one part in memory. With `depot.UnknownSize` a blob can have at most 10000 parts (about 160 GB at the default part size): pass the size for larger blobs. A failed upload is aborted, so no parts are left to pay for. Set a lifecycle rule "abort incomplete multipart uploads after 1 day" on the bucket anyway, for uploads cut off by a crash.
- Server errors (5xx), throttling and network errors are retried up to `MaxAttempts` (default 5) with exponential backoff, honouring `Retry-After` and the context.
- `PutNew` sends `If-None-Match: *`. AWS supports it since 2024, and MinIO does (tested in CI). Whether Hetzner and B2 honour it has not been verified yet: a service that ignores the header overwrites instead. Before relying on PutNew for locks with a provider, run the live tests against it (see [[Development|Development]]); they include concurrent PutNew racers.
- If the response to a PutNew is lost and the request is retried, the retry can report `ErrExists` for the blob the first attempt stored. Locks should hold an owner id, so an app can recognise its own lock.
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
