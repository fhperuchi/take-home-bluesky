# Design: minimal S3-compatible object store

Status: approved 2026-12-14. Source: `Staff SRE Coding Assignment.pdf`.

## Intent

A take-home for a Staff SRE interview at Bluesky, demoed and discussed on or around 2026-12-16.
The assignment says durability, concurrency and partial failure matter far more than S3 coverage.
The candidate must understand and be able to explain every part, so small and obvious beats clever.

## Goals

- PutObject, GetObject (with Range), HeadObject, DeleteObject, ListObjectsV2 (prefix, pagination).
- Correct ETags and HTTP status codes.
- Works with the real `aws s3api` CLI and several client libraries.
- **Core promise: a 200 on PUT means the object survives a crash. An interrupted PUT never leaves a partial object.**
- The candidate understands the finished solution: a written walkthrough, a demo script and practice questions.

## Non-goals

SigV4 verification, auth, ACLs, versioning and multi-node (excluded by the assignment).
Multipart upload, CopyObject, DeleteObjects, ListBuckets, DeleteBucket and metrics (our scoping).

## Anti-goals

- Importing an S3-compatible system, or an embedded database to do the engine's job.
- Reporting success for something that was not done. Unsupported requests fail loudly.

## Constraints

- Go, standard library only. The server's `go.mod` has no `require` lines.
- Roughly 4-6 hours of work; target about 1,000 lines excluding tests.
- Runs on macOS (demo) and Linux. The demo machine has about 14 GB of free disk.

## Approaches

| | Trade-off |
|---|---|
| **A. One file per object (chosen)** | One commit point, the rename. Costs a startup scan and one inode per object. |
| B. Append-only segments | Good for tiny blobs. Needs compaction, the riskiest part to write and defend. |
| C. Blob files plus a metadata log | Faster startup. Data and log can disagree after a crash, so recovery is harder. |

The candidate chose Go and approach A.

## Storage engine

### Layout

```
data/
  LOCK                      flock: a second server on the same folder refuses to start
  tmp/                      uploads in progress; emptied at startup
  buckets/<bucket>/<sha256 hex of key>
```

Hashing the key prevents path traversal, filename-length limits, and `Foo`/`foo` colliding on macOS.

### Object file

```
[ object bytes ][ footer: JSON ][ trailer: footer length, footer CRC32C, magic ]
```

- The footer holds key, size, MD5, CRC32C, client checksum, modified time, content headers and user metadata.
- It goes at the end because hashes are known only after streaming. Data starts at offset 0, so Range is a plain seek.
- Data and metadata share one file and are committed together, so a crash cannot separate them.

### PUT

1. Validate the request. Check free space against the declared length.
2. Stream the body to a file in `tmp/`, computing hashes on the way. Memory use is constant. No lock is held.
3. Verify the length and every checksum the client sent.
4. Write the footer and fsync the file.
5. Take the key's lock. Rename into place (**commit point**), fsync the bucket folder, update the index. Release.
6. Return 200.

Any failure before the rename deletes the temp file and leaves the old object untouched.

### GET, HEAD, DELETE

- **GET/HEAD** take the key's read lock only to open the file. The open file stays a stable snapshot even if
  the key is overwritten or deleted mid-download.
- **Full GETs** check CRC32C while streaming. On a mismatch the server drops the connection before the last
  bytes, so the client sees an error rather than silently bad data. Range reads are not verified.
- **DELETE** unlinks, fsyncs the folder, updates the index and returns 204. Deleting a missing key is also 204.

### Concurrency

- 256 lock stripes, chosen by hash of bucket and key. Writes to different keys rarely wait on each other.
- Concurrent PUTs to one key: the last to commit wins, and the result is always one whole object.
- Readers do not see an object until its commit finishes, because the key's write lock is held through the fsync.
  The exception is a failed folder fsync, covered below.

### Listing

An in-memory sorted list of keys per bucket, rebuilt from footers at startup and guarded by a read/write lock.
A page costs a binary search plus the page size. Continuation tokens encode the last key returned, so they hold
no server state and survive restarts. Keys changed while a client is paging may or may not appear.

## Failure modes

| Failure | Behaviour |
|---|---|
| Client disconnects or stalls mid-upload | Temp file removed; old object intact |
| Process killed mid-upload | Old object intact; temp file cleaned at next startup |
| Killed after rename, before the reply | Object is whole; the client's retry is safe |
| Disk full | 507, temp file removed. A 1 GiB reserve is kept free by default |
| Checksum or length mismatch | 400, nothing committed |
| File fsync fails | 500, temp file removed, old object intact |
| Folder fsync fails after rename | Outcome unknown: 500, then all writes return 503 until restart. Retrying a failed fsync is not safe |
| Committed file is damaged | Detected at startup if the footer or size is wrong: logged and not listed. GET returns 500, not a misleading 404. Damaged object bytes are caught on a full GET. PUT replaces the file, DELETE removes it |
| Disk lost | Data lost. Replication is out of scope |

## HTTP layer

- Path-style URLs only. Routing is by hand because Go's `ServeMux` rewrites keys containing `//` or `..`.
- CreateBucket and HeadBucket exist so clients can set up. PUT to a missing bucket is 404 `NoSuchBucket`.
- **`aws-chunked` uploads are decoded.** Chunk signatures are ignored; trailing checksums are verified.
- Client checksums verified: Content-MD5, literal `x-amz-content-sha256`, and CRC32, CRC32C, CRC64NVME, SHA1 and
  SHA256. Any other checksum algorithm is rejected. Verified checksums are stored and returned.
- ETag is the quoted hex MD5 of the content.
- Range: `a-b`, `a-` and `-n` give 206; unsatisfiable gives 416; malformed or multiple ranges give a full 200.
- GET and HEAD support If-Match, If-None-Match, If-Modified-Since, If-Unmodified-Since and If-Range (412/304).
- ListObjectsV2 supports prefix, delimiter (used by `aws s3 ls`), max-keys, start-after, continuation-token and
  encoding-type.
- Errors use S3's XML format and codes.
- **Unknown query parameters, copy headers and conditional PUTs return 501.** Otherwise an UploadPart would be
  stored as a whole object, or a CopyObject as an empty one. The SDKs' harmless `x-id` parameter is allowed.
- No object size cap beyond disk space. Keys are limited to 1,024 bytes and user metadata to 2 KB, as in S3.
- One structured log line per request, with a request ID. Stalled connections time out after 60 seconds.

## Safe execution

- Listens on `127.0.0.1:9000` by default. Binding elsewhere takes an explicit flag and logs a no-auth warning.
- Writes only inside the data folder, default `./data`.
- SIGINT and SIGTERM let running requests finish, for up to 30 seconds.

## Code layout

```
main.go                flags, server lifecycle
internal/store/        the engine: files, commit, locks, index, recovery
internal/s3api/        HTTP, aws-chunked, ranges, XML, errors
e2e/                   tests using real clients
README.md              what, how to run, how to exercise, scoping, failure modes, next steps
docs/WALKTHROUGH.md    code explanation, demo script, likely interview questions
```

## Testing

1. **Engine tests** with injected failures at write, file fsync, rename and folder fsync.
2. **Crash test:** start the real server, overwrite objects continuously, `kill -9` it repeatedly, restart, and
   check that every acknowledged object is present and whole.
3. **Concurrency tests** under Go's race detector: mixed PUT, GET, DELETE and LIST on shared keys.
4. **End to end:** AWS CLI v2, boto3 and the AWS SDK for Go v2, which lives in its own module so the server stays
   dependency-free. Covers every operation, error codes, odd keys, pagination and a 1 GB upload with a memory check.

`kill -9` proves recovery from a process crash, not from power loss. Power-loss safety rests on the fsync order.
Go's `File.Sync` uses `F_FULLFSYNC` on macOS, confirmed in the installed Go 1.27.4 source. The README will say this.

## Left to the builder

Function names, log fields, XML details, exact buffer sizes and the number of crash-test rounds.

## What we would do next

Multipart upload, background scrubbing with per-block checksums, metrics, a persisted index for faster startup,
packing small objects into segments, then replication.
