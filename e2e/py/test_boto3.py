"""boto3-specific behaviour, ported from e2e/boto3_test.py."""
import pytest

from helpers import error_of, md5_etag

BODY = b"0123456789" * 1000
ODD_KEY = "odd/ção 日本 + % //../?&#.txt"


@pytest.mark.parametrize("algorithm", ["CRC32", "CRC32C", "CRC64NVME", "SHA1", "SHA256"])
def test_put_and_get_with_checksum(s3, bucket, algorithm):
    key = f"sum/{algorithm}"
    put = s3.put_object(Bucket=bucket, Key=key, Body=BODY, ChecksumAlgorithm=algorithm)
    got = s3.get_object(Bucket=bucket, Key=key, ChecksumMode="ENABLED")
    assert put["ETag"] == got["ETag"] == md5_etag(BODY)
    assert got["Body"].read() == BODY
    assert put[f"Checksum{algorithm}"] == got[f"Checksum{algorithm}"]


def test_odd_key_round_trip(s3, bucket):
    s3.put_object(Bucket=bucket, Key=ODD_KEY, Body=b"odd", Metadata={"a": "b"})
    assert s3.get_object(Bucket=bucket, Key=ODD_KEY)["Body"].read() == b"odd"
    assert s3.list_objects_v2(Bucket=bucket, Prefix="odd/")["Contents"][0]["Key"] == ODD_KEY
    assert s3.head_object(Bucket=bucket, Key=ODD_KEY)["Metadata"] == {"a": "b"}


def test_suffix_range(s3, bucket):
    s3.put_object(Bucket=bucket, Key="k", Body=BODY)
    got = s3.get_object(Bucket=bucket, Key="k", Range="bytes=-3")
    assert got["ResponseMetadata"]["HTTPStatusCode"] == 206
    assert got["Body"].read() == b"789"


def test_paginator(s3, bucket):
    keys = [f"page/{i:03}" for i in range(25)]
    for k in keys:
        s3.put_object(Bucket=bucket, Key=k, Body=b"")
    pages = list(
        s3.get_paginator("list_objects_v2").paginate(Bucket=bucket, Prefix="page/", PaginationConfig={"PageSize": 10})
    )
    assert [p["KeyCount"] for p in pages] == [10, 10, 5]
    assert [o["Key"] for p in pages for o in p["Contents"]] == keys


@pytest.mark.parametrize(
    "call, kwargs, want",
    [
        ("get_object", {"Key": "nope"}, (404, "NoSuchKey")),
        ("get_object", {"Key": "k", "Range": "bytes=999999-"}, (416, "InvalidRange")),
        ("get_object", {"Key": "k", "IfMatch": '"x"'}, (412, "PreconditionFailed")),
        ("put_object", {"Key": "k2", "Body": b"x", "ContentMD5": "A" * 22 + "=="}, (400, "BadDigest")),
    ],
    ids=["no-such-key", "invalid-range", "precondition-failed", "bad-digest"],
)
def test_error_codes(s3, bucket, call, kwargs, want):
    s3.put_object(Bucket=bucket, Key="k", Body=BODY)
    assert error_of(getattr(s3, call), Bucket=bucket, **kwargs) == want


def test_head_missing_key_is_404(s3, bucket):
    assert error_of(s3.head_object, Bucket=bucket, Key="nope")[0] == 404


def test_bad_digest_put_does_not_create_the_object(s3, bucket):
    error_of(s3.put_object, Bucket=bucket, Key="k", Body=b"x", ContentMD5="A" * 22 + "==")
    assert error_of(s3.head_object, Bucket=bucket, Key="k")[0] == 404


def test_delete(s3, bucket):
    s3.put_object(Bucket=bucket, Key=ODD_KEY, Body=b"odd")
    assert s3.delete_object(Bucket=bucket, Key=ODD_KEY)["ResponseMetadata"]["HTTPStatusCode"] == 204
    assert error_of(s3.get_object, Bucket=bucket, Key=ODD_KEY) == (404, "NoSuchKey")
