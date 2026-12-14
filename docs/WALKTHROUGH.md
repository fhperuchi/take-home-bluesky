# Walkthrough

How the code works, and how to defend it. For running it, see the [README](../README.md).

## The idea in one minute

An object is one file. An upload is written to `tmp/`, flushed to disk, and then **renamed** into place. The filesystem
makes a rename all-or-nothing, so a crash leaves the old object or the new one, never a mix. There is no database and no
log that could disagree with the data.

```
data/
  LOCK                             one server per folder
  tmp/put-123                      uploads in progress, deleted at startup
  buckets/demo/<sha256 of key>     [ object bytes ][ metadata as JSON ][ length | CRC32C | magic ]
```

## Where things are

| File | Job |
|---|---|
| `main.go` | Flags, startup, graceful shutdown |
| `internal/store/put.go` | **Start here:** write, fsync, then commit by renaming |
| `internal/store/object.go` | Open and stream an object |
| `internal/store/store.go` | `commit`, the step PUT and DELETE share; buckets, locks, disk errors |
| `internal/store/recover.go` | Startup: lock, clean, rebuild the key list |
| `internal/store/index.go` | Sorted key list, prefixes, pages |
| `internal/store/format.go` | Metadata at the end of each file |
| `internal/store/fsops.go` | The four disk calls that tests can make fail |
| `internal/s3api/handler.go` | Routing, logging, timeouts |
| `internal/s3api/{put,get,list}.go` | One file per group of operations |
| `internal/s3api/chunked.go` | Unwraps the `aws-chunked` upload format |
| `internal/s3api/checksum.go` | Verifies the client's checksums |
| `internal/s3api/errors.go` | Maps engine errors to S3 codes and HTTP statuses |

`store` knows nothing about HTTP, and `s3api` never touches the disk.

![Request flows](flows.png)

## Follow a PUT

1. **`handler.go` `route`** splits the path into bucket and key. Unknown query parameters get a `501`.
2. **`s3api/put.go` `put`** rejects unsupported headers, picks the checksums to verify, and unwraps `aws-chunked`.
3. **`store/put.go` `Put`** checks free space and creates the temp file. A `defer` deletes it unless the commit happened.
4. **`writeObject`** copies 256 KB at a time while computing MD5 and CRC32C. No lock is held, so a slow client blocks nobody.
   It then checks the length and calls `Finalize` to verify the client's checksums.
5. It writes the metadata and calls **fsync on the file**.
6. **`commit`** in `store.go` takes the key's lock, **renames**, calls **fsync on the folder**, and updates the key list.
7. The client gets `200` with the MD5 as the ETag.

### Why two fsyncs?

- **File fsync, before the rename.** Without it, a power cut could leave the new name pointing at missing data.
- **Folder fsync, after the rename.** The rename changes the folder, and that change also sits in memory until flushed.
  Without it, an acknowledged object could vanish.

`TestDurabilityOrder` fails if anyone changes this order.

## Follow a GET

1. **`store/object.go` `Get`** takes the key's read lock only while opening the file, then checks the metadata.
2. **`s3api/get.go` `get`** applies `If-Match` and friends (`412`, `304`), then the range (`206`, `416`).
3. **`Stream`** sends the bytes. For a whole object it holds back the last chunk until the CRC32C matches. The `200` has
   already gone out by then, so on a mismatch the server cuts the connection and the client sees an incomplete download.

An overwrite or delete during a download does no harm: an open file keeps its bytes after its name is replaced.

HEAD is the same code without the body. DELETE removes the file, fsyncs the folder and returns `204`, even if the key
never existed, as S3 does.

## Listing

Each bucket has a sorted list of keys in memory. A page is a binary search plus up to 1,000 steps. The continuation token
is the last key returned, encoded, so the server remembers nothing between pages. Paging survives restarts, and it still
works if that key is deleted.

## Concurrency

- 256 locks, chosen by a hash of bucket and key. Only commits, deletes and file opens take them.
- Two PUTs to one key: both upload in parallel, and the last to commit wins.
- A reader cannot see an object before it is durable, because the commit holds the lock through the folder fsync.
- Folder fsyncs run one at a time, across the whole store. If one fails, every write still waiting fails too.
- One separate lock protects the key list, and it is never held during disk work.

## Recovery

`recover.go` takes the folder lock, empties `tmp/`, reads every object's metadata to rebuild the key lists, and fsyncs the
folders before serving. That last step covers a process that died between a rename and its fsync. Damaged files are logged
and skipped, so one bad object cannot stop the server.

## Measured on the development laptop

| | |
|---|---|
| Small PUT, engine only | 10 ms median, 19 ms p99, nearly all fsync |
| 32 parallel writers | About 125 PUTs per second |
| Startup with 50,000 objects | 1.8 s |
| One page of 1,000 keys | 26 µs |
| Peak memory, 1 GB upload and download | 18 MB |

## Likely questions

**What exactly does a 200 promise?**
The file and its folder entry were both fsynced. It survives a process crash, and a power cut if the drive honours flushes.

**How do you know it works?**
`TestKillNine` kills the real server 20 times under load and checks every acknowledged object. One run acknowledged 441
PUTs and lost none. The test can also fail: in `Put`, replace `os.CreateTemp(...)` with
`os.Create(s.objectPath(in.Bucket, in.Key))`, so it writes in place, and the first round reports damaged objects.

**What does that test not prove?**
Power loss. The kernel survives `kill -9` and still writes its cache. The order of fsyncs is tested, but a real power-cut
test needs something like `dm-log-writes` on Linux or pulling the plug on a VM.

**Why stop all writes after a failed folder fsync?**
After a failed fsync, Linux can mark the lost pages as clean, so the next fsync succeeds without the data being on disk.
PostgreSQL hit this in 2018 and now crashes on purpose. Restarting re-reads the true state from disk.

**Why do folder fsyncs run one at a time?**
A code review found a bug here. Two PUTs rename in the same folder, and the first one's fsync fails. That fsync may have
covered both renames, but the second PUT then ran its own fsync, got a success it could not trust, and returned `200`.
Now the fsync and the check for an earlier failure share one lock (`syncDir` in `store.go`), and
`TestFolderSyncFailureAlsoFailsWritesInFlight` covers PUT, DELETE and bucket creation. It cost about 30% of peak write
speed, from 180 to 125 PUTs per second. Group commit, where one fsync serves many waiting writes, would win that back.

**Why not stop after a failed file fsync too?**
That file was never visible. Deleting it and returning an error is safe.

**What if the server dies after the rename but before replying?**
The client sees an error, but the object is there. PUT is idempotent, so a retry is safe. The test hits this case: 50 times
in one run.

**Why hash the keys into file names?**
Keys can contain `../`, be 1,024 bytes long, or differ only by case. Hashing solves all three. The cost is that you cannot
browse the folder by hand.

**Why not SQLite for metadata?**
The assignment asks for our own engine. Also, two stores must be kept in agreement after a crash; one file cannot disagree
with itself.

**What breaks first at scale?**
Small writes, at two fsyncs each. Then memory and startup time, which grow with the number of objects. Then one very large
folder per bucket. For many small blobs I would append them to shared segment files and fsync in groups. That needs
compaction, which is why I left it out.

**Is MD5 safe here?**
It is not an integrity or security feature here; S3 clients expect it as the ETag. CRC32C detects damage.

**Is an S3 ETag always the MD5?**
No. For multipart uploads it is an MD5 of the part MD5s plus `-N`. We have no multipart, so here it always is.

**Are range reads verified?**
Only the metadata. One checksum covers the whole object, so checking a range would mean reading all of it. Checksums per
block would fix this.

**Can a GET be delayed by a PUT?**
Yes, if both keys share a lock. The GET then waits for that PUT's folder fsync, and for any fsyncs queued ahead of it:
a few milliseconds normally, more under heavy writes.

**What happens when the disk fills up?**
Uploads that would break the 1 GiB reserve are refused with `507` before any data is read. Parallel uploads can still pass
that check together; then the write fails, the temp file is deleted, and the old object stays.

**Why skip multipart upload?**
It was not asked for, and it adds its own durable state: parts, completion and cleanup. It would come first next. Until
then it returns `501`, because ignoring `partNumber` would overwrite an object with one part of it.

## Known weak points

Say these before they are asked.

- One copy of the data, with no background check for damage.
- Range reads are not checked against the data checksum.
- Every key is held in memory, and startup reads every file's metadata.
- No metrics, only one log line per request.
- No limit on simultaneous connections.
- About 1,700 lines, more than the 1,000 planned. Most of the extra is S3 protocol detail: checksums, chunked uploads,
  conditional requests.
