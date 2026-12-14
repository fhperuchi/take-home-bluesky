// Uploading a stream makes this SDK use the aws-chunked format with a trailing checksum.
import assert from "node:assert/strict";
import { Readable } from "node:stream";
import { S3Client, CreateBucketCommand, PutObjectCommand, GetObjectCommand } from "@aws-sdk/client-s3";

const s3 = new S3Client({ forcePathStyle: true });
const Bucket = "jssdk", Key = "stream";
await s3.send(new CreateBucketCommand({ Bucket }));

const chunk = "x".repeat(100_000);
const sent = {};
s3.middlewareStack.add((next) => (args) => {
  Object.assign(sent, args.request.headers);
  return next(args);
}, { step: "finalizeRequest", priority: "low" });

await s3.send(new PutObjectCommand({
  Bucket, Key, Body: Readable.from(Array(20).fill(Buffer.from(chunk))), ContentLength: 2_000_000,
}));
assert.equal(sent["content-encoding"], "aws-chunked");
assert.ok(sent["x-amz-trailer"], "expected a trailing checksum");

const got = await s3.send(new GetObjectCommand({ Bucket, Key }));
assert.equal(await got.Body.transformToString(), chunk.repeat(20));
assert.equal(got.ContentEncoding, undefined);
console.log(`  ok    streamed upload with ${sent["x-amz-trailer"]} trailer`);
