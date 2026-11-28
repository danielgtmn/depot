# Guarantees

Every backend keeps these, and the conformance suite in `storetest` checks each of them on every backend.

| | Guarantee |
|---|---|
| **Names** | Every method checks the name with `depot.ValidName` (List: `ValidPrefix`) before any I/O and returns `ErrInvalidName`. Put options are checked with `CheckPutOptions` everywhere, even where they are not kept. |
| **Atomic Put** | Until Put returns successfully, readers see the old blob or none. A failed or canceled Put, or a reader with the wrong length (`ErrSize`), leaves the old blob. Nothing half-written is ever visible, not in Get and not in List. |
| **PutNew** | Stores only if the name is free, otherwise `ErrExists` and the existing blob is untouched. Of concurrent PutNew calls for one name, exactly one succeeds. |
| **Not found** | Get, GetRange and Stat of a missing name return `ErrNotFound`. Delete (and `DeleteMany`) of a missing name succeeds. |
| **Ranges** | `GetRange(name, offset, length)`: a negative length reads to the end; the range is cut to the blob; an offset at or past the end gives an empty reader. A negative offset is an error. |
| **List** | Calls fn for every blob whose name starts with the prefix (a plain string prefix), however many there are. Order unspecified. An error from fn stops List and is returned. |
| **Context** | A canceled context stops every method with `context.Canceled`, also in the middle of a Put (nothing stored) or while reading a Get. |
| **Concurrency** | A Store is safe for concurrent use. Concurrent Puts of one name leave one of them, complete. Writes succeed while other calls delete the last blobs of the same folder (which file-based backends remove). |

## Where backends differ

- **Names as directories.** On file-based backends (local, SFTP) a name cannot be both a blob and a directory: `a` and `a/b` cannot both exist. Choose names so that no name is another name followed by `/…`; the suite does not use such pairs.
- **Case.** On case-insensitive file systems `A` and `a` are the same blob. Use lower-case names to be safe.
- **What is kept.** Only some backends keep ContentType and Metadata and report an ETag; the others check the options and drop them (see [[Backends|Backends]]).
