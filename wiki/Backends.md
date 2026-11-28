# Backends

| Package | Stores in | ContentType, Metadata, ETag | Presigned URLs |
|---|---|---|---|
| `local` | a local directory | checked, not kept | no |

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
