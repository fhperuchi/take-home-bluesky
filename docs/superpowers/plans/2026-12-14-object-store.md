# Object Store Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A minimal S3-compatible object store with its own crash-safe storage engine, proven with real S3 clients.

**Architecture:** `internal/store` owns files, commits, locks, the key index and recovery, and knows nothing about HTTP.
`internal/s3api` translates S3 requests into store calls. `main.go` wires them together and handles shutdown.

**Tech Stack:** Go 1.27 standard library. Tests also use AWS CLI v2, boto3 (through `uv`) and AWS SDK for Go v2.

**Spec:** `docs/superpowers/specs/2026-12-14-object-store-design.md`

## Global Constraints

- The server's `go.mod` has no `require` lines.
- About 1,000 lines of Go excluding tests. Comments explain why, not what.
- Default address `127.0.0.1:9000`, data folder `./data`, free-space reserve 1 GiB.
- Keys up to 1,024 bytes; user metadata up to 2 KB; 60 s stall timeout; 30 s shutdown grace.
- Unsupported requests return 501. Nothing unsupported is silently ignored.
- Tests write only to temp folders and use random free ports. Large-file tests use at most 1 GB.

## Review Focus

1. **Odd keys** (spaces, `+`, `%`, unicode, `//`, `..`, trailing `/`, both `a` and `a/b`): stored and listed exactly as sent. Task 5.
2. **`aws s3 cp` above 8 MB** starts a multipart upload: clear 501, and any existing object is untouched. Tasks 5 and 7.
3. **Empty objects:** PUT, GET and HEAD work; any Range on one is 416. Tasks 2 and 5.
4. **The key named by a continuation token is deleted between pages:** paging continues with nothing skipped or repeated. Task 3.
5. **Restart after a kill between rename and folder fsync:** startup fsyncs bucket folders before serving, so nothing is served that a power cut could still undo. Task 3.

---

### Task 1: Object file format

**Files:** Create `go.mod` (module `bskystore`), `.gitignore`, `internal/store/format.go`; test `internal/store/format_test.go`

**Interfaces — Produces:**
```go
type Checksum struct{ Algorithm, Value string } // e.g. "CRC32", base64 value
type Meta struct {
    Key      string
    Size     int64
    MD5      string            // hex; the ETag without quotes
    CRC32C   uint32            // of the object bytes
    Checksum *Checksum         // verified client checksum, or nil
    Modified time.Time
    Headers  map[string]string // Content-Type, Cache-Control, ...
    UserMeta map[string]string
}
var ErrCorrupt error
func writeFooter(w io.Writer, m Meta) error
func readFooter(f *os.File) (Meta, error) // wraps ErrCorrupt when anything is inconsistent
```
Trailer is 16 bytes, big-endian: footer length (uint32), footer CRC32C (uint32), magic `BSKYOBJ1`.

- [ ] **Step 1: Failing tests.** `TestFooterRoundTrip`: metadata is identical after write and read, for 0-byte and 1 MB data.
  `TestFooterDetectsDamage`: each of these gives `errors.Is(err, ErrCorrupt)`: empty file, last byte cut, a flipped footer byte,
  a wrong magic, a footer length larger than the file, and an object byte removed (size mismatch).
- [ ] **Step 2:** `go test ./internal/store` fails to compile.
- [ ] **Step 3: Implement.** Bound the footer length by the file size before allocating.
- [ ] **Step 4:** `go test ./internal/store` passes. Commit `feat: add object file format`.

### Task 2: Put, get and delete with a single commit point

**Files:** Create `internal/store/store.go`, `put.go`, `object.go`, `fsops.go`; test `internal/store/store_test.go`, `fault_test.go`

**Interfaces — Produces:**
```go
var ErrNoSuchBucket, ErrBucketExists, ErrNoSuchKey, ErrNoSpace, ErrWritesDisabled, ErrIncompleteBody, ErrLocked error
type BodyError struct{ Err error } // reading the client's body failed: their fault, not the disk's
type Options struct { MinFree uint64; Log *slog.Logger }
type PutInput struct {
    Bucket, Key       string
    Body              io.Reader
    Size              int64
    Headers, UserMeta map[string]string
    Finalize          func(md5 []byte) (*Checksum, error) // runs after the body, before the footer; an error aborts
}
func Open(dir string, opt Options) (*Store, error)
func (s *Store) Close() error
func (s *Store) CreateBucket(name string) error
func (s *Store) BucketExists(name string) bool
func (s *Store) Put(in PutInput) (Meta, error)
func (s *Store) Get(bucket, key string) (*Object, error)
func (s *Store) Delete(bucket, key string) error
func (o *Object) Meta() Meta
func (o *Object) Stream(w io.Writer, off, n int64) error
func (o *Object) Close() error
```
Internal `fsOps` struct with function fields `write`, `syncFile`, `rename`, `syncDir`, so tests can inject failures.

- [ ] **Step 1: Failing behaviour tests.** `TestPutGetRoundTrip` (0 B, 1 B, 5 MB); `TestOverwriteKeepsOpenReaderStable` (a reader opened
  before an overwrite and a delete still returns the old bytes); `TestDeleteIsIdempotent`; `TestSecondOpenIsLocked` (`ErrLocked`);
  `TestMissingBucket`; `TestNoSpace` (`MinFree` set to MaxUint64 gives `ErrNoSpace`);
  `TestStreamDetectsBitRot` (flip one data byte: `ErrCorrupt`, and fewer than `Size` bytes written).
- [ ] **Step 2: Failing fault tests.** After an existing object `old`, a PUT of `new` with a failure injected:

| Injected failure | Error | Object afterwards | `tmp/` |
|---|---|---|---|
| body ends early | `ErrIncompleteBody` | old | empty |
| body read error | `BodyError` | old | empty |
| `Finalize` error | that error | old | empty |
| write gives ENOSPC | `ErrNoSpace` | old | empty |
| `syncFile` fails | error | old | empty |
| `rename` fails | error | old | empty |
| `syncDir` fails | error | new, whole; next PUT and DELETE give `ErrWritesDisabled`; GET works | empty |

- [ ] **Step 3: Implement** in the spec's PUT order. 256 `sync.RWMutex` stripes by FNV hash of bucket, NUL, key. `Stream` holds back the
  last chunk of a full read until CRC32C matches. Any `syncDir` failure sets an atomic `writesDisabled` flag.
- [ ] **Step 4:** `go test -race ./internal/store` passes. Commit `feat: add crash-safe put, get and delete`.

### Task 3: Listing and startup recovery

**Files:** Create `internal/store/index.go`, `recover.go`; modify `store.go`, `put.go`; test `index_test.go`, `recover_test.go`

**Interfaces — Produces:**
```go
type Entry struct { Key, MD5 string; Size int64; Modified time.Time }
type ListInput struct {
    Prefix, Delimiter, After string
    AfterIsPrefix            bool // After is a common prefix: skip every key under it
    Max                      int
}
type ListResult struct {
    Entries      []Entry
    Prefixes     []string
    Truncated    bool
    Last         string // last key or prefix returned
    LastIsPrefix bool
}
func (s *Store) List(bucket string, in ListInput) (ListResult, error)
```

- [ ] **Step 1: Failing list tests.** Order is by UTF-8 bytes; prefix filters; paging 2,500 keys by 1,000 gives 1000/1000/500 with no repeats;
  delimiter `/` groups prefixes and counts each once towards `Max`, including across pages; `Max` 0 is empty and not truncated;
  deleting the `After` key between pages skips and repeats nothing.
- [ ] **Step 2: Failing recovery tests.** After reopening: objects and listing are intact; leftovers in `tmp/` are gone; a file with a damaged
  footer is logged, not listed, `Get` gives `ErrCorrupt`, and a new `Put` repairs it; a file whose name does not match its key's hash is treated as damaged.
  `TestOpenSyncsBucketDirs`: every bucket folder is fsynced before `Open` returns.
- [ ] **Step 3: Implement** a sorted slice per bucket under one `RWMutex`, with binary search. Startup appends everything, then sorts once.
- [ ] **Step 4:** `go test -race ./internal/store` passes. Commit `feat: add listing and startup recovery`.

### Task 4: Upload decoding and checksums

**Files:** Create `internal/s3api/chunked.go`, `checksum.go`; test `chunked_test.go`, `checksum_test.go`

**Interfaces — Produces:**
```go
func newChunkedReader(r *bufio.Reader) *chunkedReader // io.Reader over the decoded bytes
func (c *chunkedReader) Trailers() http.Header        // valid after io.EOF
type verifier struct{ ... }
func newVerifier(h http.Header) (*verifier, error)    // picks hashes from the request headers
func (v *verifier) Write(p []byte) (int, error)
func (v *verifier) Finalize(md5 []byte, trailers http.Header) (*store.Checksum, error)
```

- [ ] **Step 1: Failing tests.** Decode signed chunks, unsigned chunks with a trailer, and an empty body. Reject a bad hex size, a missing CRLF,
  a truncated stream and a chunk header over 4 KB. For `123456789`, expect CRC32 `cbf43926`, CRC32C `e3069283` and CRC64NVME
  `ae8b14860a799888`. A mismatch gives `BadDigest`; malformed Content-MD5 gives `InvalidDigest`; a wrong literal
  `x-amz-content-sha256` gives `XAmzContentSHA256Mismatch`; an unknown algorithm gives 501 `NotImplemented`.
- [ ] **Step 2: Implement.** CRC64NVME is `crc64.MakeTable(0x9a6c9329ac4bc9b5)`.
- [ ] **Step 3:** `go test ./internal/s3api` passes. Commit `feat: decode aws-chunked uploads and verify checksums`.

### Task 5: HTTP API and server

**Files:** Create `internal/s3api/handler.go`, `put.go`, `get.go`, `list.go`, `errors.go`, `main.go`; test `internal/s3api/handler_test.go`

**Interfaces — Consumes:** everything above. **Produces:** `func New(s *store.Store, log *slog.Logger) http.Handler`;
flags `-addr`, `-data`, `-min-free`.

- [ ] **Step 1: Failing HTTP tests** with `httptest` and raw requests:

| Case | Expected |
|---|---|
| PUT, GET and HEAD | 200; ETag is the quoted MD5; HEAD has no body; metadata returned |
| DELETE, present or missing key | 204 |
| Missing key / missing bucket | 404 `NoSuchKey` / `NoSuchBucket` |
| Create bucket twice / invalid name | 409 `BucketAlreadyOwnedByYou` / 400 `InvalidBucketName` |
| Range `0-4`, `5-`, `-3`, `5-999999` | 206 with the right `Content-Range` |
| Range past the end, or any Range on an empty object | 416 `InvalidRange`, `Content-Range: bytes */size` |
| Malformed or multiple ranges | 200, full body |
| If-Match miss / If-None-Match hit / stale If-Range | 412 / 304 / 200 full body |
| PUT without a length | 411 `MissingContentLength` |
| Key over 1,024 bytes / metadata over 2 KB | 400 `KeyTooLongError` / `MetadataTooLarge` |
| `?uploads`, `?partNumber=1&uploadId=x`, `?acl`, `x-amz-copy-source`, PUT with `If-None-Match` | 501 `NotImplemented`, existing object unchanged |
| Store errors: no space / writes disabled / corrupt | 507 / 503 `ServiceUnavailable` / 500 `InternalError` |
| List: bad token / `max-keys=5000` / no `list-type=2` | 400 `InvalidArgument` / capped at 1000 / 501 |
| Odd keys from Review Focus 1 | round-trip and list exactly, with and without `encoding-type=url` |

- [ ] **Step 2: Implement.** Route from `r.URL.EscapedPath()`, unescaping once. Allow only known query parameters per operation, plus `x-id`.
  Continuation token is base64url of `k` or `p` plus the key or prefix. Extend connection deadlines as bytes move. On `ErrCorrupt` mid-stream,
  `panic(http.ErrAbortHandler)`.
- [ ] **Step 3:** `go vet ./... && go test -race ./...` passes. Start the binary; `aws s3api create-bucket`, `put-object` and `get-object` work.
  Commit `feat: add S3 HTTP API`.

### Task 6: Crash and concurrency proof

**Files:** Create `crash_test.go` (package `main`), `internal/store/concurrency_test.go`

- [ ] **Step 1:** `TestConcurrentMixedOps`: 32 goroutines run PUT, GET, DELETE and LIST on 8 shared keys. Every GET returns one whole version
  whose MD5 matches its metadata. At the end, the listing equals what `Get` finds.
- [ ] **Step 2:** `TestKillNine`: build the real binary, then run 20 rounds. Eight writers each overwrite their own key with numbered, self-describing
  objects; SIGKILL at a random moment; restart. Each key must hold its last acknowledged version or the one in flight, whole, and `tmp/` must be empty.
- [ ] **Step 3: Check that the tests can fail.** Temporarily write straight to the final path instead of renaming: `TestKillNine` must fail. Revert.
- [ ] **Step 4:** `go test -race -count=1 ./...` passes. Commit `test: prove recovery from kill -9 and concurrent access`.

### Task 7: End-to-end with real clients

**Files:** Create `e2e/run.sh`, `e2e/boto3_test.py`, `e2e/gosdk/go.mod`, `e2e/gosdk/main.go`

- [ ] **Step 1:** `run.sh` builds and starts the server in a temp folder on a free port, with dummy credentials and an isolated AWS config so the
  user's real AWS account is never contacted. It cleans up on exit and returns non-zero on any failure.
- [ ] **Step 2: AWS CLI checks.** All five operations, Range, `--prefix`, `--max-items` with `--starting-token`, 404 on a missing key, `aws s3 ls`,
  a small `aws s3 cp`, and a 9 MB `aws s3 cp` that fails with `NotImplemented`.
- [ ] **Step 3: boto3 and Go SDK checks.** Each covers all five operations, the paginator, every checksum algorithm the client offers among the
  five supported, an odd key, and error codes.
- [ ] **Step 4: 1 GB upload and download.** MD5 matches and the server's peak memory stays under 100 MB.
- [ ] **Step 5:** `./e2e/run.sh` ends with `ALL PASSED`. Commit `test: add end-to-end tests with real S3 clients`.

### Task 8: README, walkthrough and final review

**Files:** Create `README.md`, `docs/WALKTHROUGH.md`, `demo.sh`

- [ ] **Step 1: README**, short: what it is, run, exercise, scoping rationale, failure modes, what `kill -9` does not prove, next steps, and that
  an LLM assisted.
- [ ] **Step 2: Walkthrough:** one PUT and one GET followed through the code with file and line references, why each fsync exists, the locking,
  recovery, and 15 likely interview questions with answers, including the design's real weaknesses.
- [ ] **Step 3: `demo.sh`:** paced demo of the five operations, then `kill -9` mid-upload, restart, and the old object intact.
- [ ] **Step 4:** Run every README command and `demo.sh` from a clean copy. Review the full code against the spec and fix what it finds.
  Re-run all tests. Commit `docs: add README, walkthrough and demo`.

### Task 9: Flow diagram (requested by the user)

**Files:** Create `docs/flows.excalidraw`, made with the `excalidraw` skill after the code is final

- [ ] **Step 1:** One diagram covering PutObject, GetObject (with Range), HeadObject, DeleteObject and ListObjectsV2 (prefix and pagination), showing
  where the ETag is computed and returned, and which HTTP status code each branch gives. Every box and code must match the finished code.
- [ ] **Step 2:** Render it, check it is readable, and link it from `README.md` and `docs/WALKTHROUGH.md`.

**Execution note:** run natively in one session. Commit steps are skipped until the user approves creating a git repository.
