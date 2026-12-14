import hashlib

import boto3
from botocore.exceptions import ClientError

s3 = boto3.client("s3")  # endpoint and credentials come from e2e/run.sh
BUCKET = "boto"


def ok(name):
    print(f"  ok    {name}")


def error_of(call, **kwargs):
    try:
        call(Bucket=BUCKET, **kwargs)
    except ClientError as e:
        return e.response["ResponseMetadata"]["HTTPStatusCode"], e.response["Error"]["Code"]
    raise AssertionError("call succeeded")


s3.create_bucket(Bucket=BUCKET)

body = b"0123456789" * 1000
etag = f'"{hashlib.md5(body).hexdigest()}"'
for algorithm in ["CRC32", "CRC32C", "CRC64NVME", "SHA1", "SHA256"]:
    key = f"sum/{algorithm}"
    put = s3.put_object(Bucket=BUCKET, Key=key, Body=body, ChecksumAlgorithm=algorithm)
    got = s3.get_object(Bucket=BUCKET, Key=key, ChecksumMode="ENABLED")
    assert put["ETag"] == got["ETag"] == etag
    assert got["Body"].read() == body
    assert put[f"Checksum{algorithm}"] == got[f"Checksum{algorithm}"]
ok("put and get with all five checksum algorithms")

key = "odd/ção 日本 + % //../?&#.txt"
s3.put_object(Bucket=BUCKET, Key=key, Body=b"odd", Metadata={"a": "b"})
assert s3.get_object(Bucket=BUCKET, Key=key)["Body"].read() == b"odd"
assert s3.list_objects_v2(Bucket=BUCKET, Prefix="odd/")["Contents"][0]["Key"] == key
assert s3.head_object(Bucket=BUCKET, Key=key)["Metadata"] == {"a": "b"}
ok("odd key round trip")

got = s3.get_object(Bucket=BUCKET, Key="sum/CRC32", Range="bytes=-3")
assert got["ResponseMetadata"]["HTTPStatusCode"] == 206 and got["Body"].read() == b"789"
ok("range")

keys = [f"page/{i:03}" for i in range(25)]
for k in keys:
    s3.put_object(Bucket=BUCKET, Key=k, Body=b"")
pages = list(s3.get_paginator("list_objects_v2").paginate(Bucket=BUCKET, Prefix="page/", PaginationConfig={"PageSize": 10}))
assert [p["KeyCount"] for p in pages] == [10, 10, 5]
assert [o["Key"] for p in pages for o in p["Contents"]] == keys
ok("paginator")

assert error_of(s3.get_object, Key="nope") == (404, "NoSuchKey")
assert error_of(s3.head_object, Key="nope")[0] == 404
assert error_of(s3.get_object, Key="sum/CRC32", Range="bytes=999999-") == (416, "InvalidRange")
assert error_of(s3.get_object, Key="sum/CRC32", IfMatch='"x"') == (412, "PreconditionFailed")
assert error_of(s3.put_object, Key="k", Body=b"x", ContentMD5="A" * 22 + "==") == (400, "BadDigest")
ok("error codes")

assert s3.delete_object(Bucket=BUCKET, Key=key)["ResponseMetadata"]["HTTPStatusCode"] == 204
assert error_of(s3.get_object, Key=key) == (404, "NoSuchKey")
ok("delete")
