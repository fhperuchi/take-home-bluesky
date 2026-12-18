# bskystore

A minimal S3-compatible object store in Go. It stores objects on local disk with its own storage engine and uses only
the standard library.

**The promise:** a `200` on PUT means the object survives a crash. An interrupted PUT never leaves a partial object.

## Run

Needs Go 1.27+ and, to follow the examples, AWS CLI v2.

```sh
go run .          # listens on 127.0.0.1:9000, stores in ./data
```

Options: `-addr`, `-data`, and `-min-free` (free bytes to keep in reserve, 1 GiB by default).
The reserve is checked when each upload starts, so parallel uploads can exceed it.

## Use

In a second terminal. The credentials are dummies: clients need some in order to sign, but the server does not check them.

```sh
export AWS_ENDPOINT_URL=http://127.0.0.1:9000 AWS_REGION=us-east-1
export AWS_ACCESS_KEY_ID=test AWS_SECRET_ACCESS_KEY=test
echo "hello bluesky" > hello.txt
aws --version
aws s3api create-bucket --bucket demo

# PutObject
aws s3api put-object --bucket demo --key docs/hello.txt --body hello.txt

# GetObject, whole and as a range
aws s3api get-object --bucket demo --key docs/hello.txt out.txt
aws s3api get-object --bucket demo --key docs/hello.txt --range bytes=0-4 part.txt

# HeadObject
aws s3api head-object --bucket demo --key docs/hello.txt

# ListObjectsV2, with a prefix and one page at a time
aws s3api list-objects-v2 --bucket demo --prefix docs/
aws s3api list-objects-v2 --bucket demo --max-keys 1
# ListObjectsV2 paginated list
echo hi > /tmp/hi.txt
for k in a.txt b.txt c.txt d.txt e.txt; do
  aws s3api put-object --bucket demo --key $k --body /tmp/hi.txt >/dev/null
done
aws --no-cli-pager s3api list-objects-v2 --bucket demo --max-keys 1 --no-paginate --query '[Contents[].Key, NextContinuationToken]'
aws --no-cli-pager s3api list-objects-v2 --bucket demo --max-keys 1 --no-paginate --continuation-token <NextContinuationToken> --query '[Contents[].Key, NextContinuationToken]'

# DeleteObject
aws s3api delete-object --bucket demo --key docs/hello.txt
```

Other clients need path-style URLs: `UsePathStyle` in Go, `forcePathStyle` in JavaScript.

## Test

```sh
# Go tests with the race detector, including 20 rounds of kill -9 under load
go test -race -count=1 ./...

# AWS CLI, boto3, and the AWS SDKs for Go and JavaScript; needs uv, node and 4 GB of free disk
./e2e/run.sh

# pytest suite: boto3, core S3 behaviour, and kill -9 durability, one result per test
uv run --no-project --with pytest --with 'boto3[crt]' pytest e2e/py

# Guided demo, including a crash in the middle of an upload
./demo.sh
```

## How it works

Each object is one file: its bytes, then its metadata, then a checksum of the metadata.

1. Stream the upload to a file in `tmp/`, computing the MD5 (the ETag) and verifying the client's checksums.
2. Fsync the file.
3. Rename it into the bucket folder. **This is the only commit point.**
4. Fsync the folder, update the in-memory key list, and reply `200`.

![Request flows](docs/flows.png)

[docs/WALKTHROUGH.md](docs/WALKTHROUGH.md) explains the code in detail. The diagram is editable:
open [docs/flows.excalidraw](docs/flows.excalidraw) at excalidraw.com.

## Scope

The effort went into durability, concurrency and partial failure rather than S3 coverage.

- **Added beyond the five operations:** CreateBucket and HeadBucket, so clients have somewhere to write.
- **Left out:** multipart (faster) upload, so `aws s3 cp` fails above 8 MB. Use `s3api put-object`, which is limited only by disk space (tested at 1 GB).
- **Out of scope in the assignment:** signature checks, auth, ACLs, versioning, multiple nodes.
- Anything unsupported returns `501`. Ignoring it could store one part of a multipart upload as the whole object.

## Failure modes

| Failure | What happens |
|---|---|
| Client disconnects, stalls for 60 s, or sends bad data | Error, old object intact |
| Server killed during an upload | Old object intact, leftovers removed at startup |
| Server killed after the rename, before the reply | New object is complete, and a retry is safe |
| Disk full | `507`, old object intact |
| File fsync fails | `500`, old object intact |
| Folder fsync fails | `500`, then `503` for all writes until restart, because the disk state is unknown |
| Stored file is damaged | Full GETs fail instead of returning bad data. Range reads only check the metadata |
| Disk lost | Data lost: there is one copy |

`kill -9` tests prove recovery from a process crash, not from a power cut. Power-cut safety depends on the order of the
fsyncs, which a test pins, and on the drive honouring them.

## Next steps

1. Multipart upload
2. Checksums per block, to verify range reads, and background scrubbing
3. Metrics: latency, fsync time, errors, free space
4. Group commit, then packing small objects together: each PUT now costs two fsyncs, about 10 ms on a laptop
5. A saved index for faster startup: 50,000 objects now take about 2 s
6. Replication

Built with the help of an LLM (Claude).
