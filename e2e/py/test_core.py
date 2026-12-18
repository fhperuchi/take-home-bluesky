"""Core S3 behaviour, ported from the AWS CLI checks in e2e/run.sh."""
import pytest

from helpers import error_of, md5_etag

HELLO = b"hello bluesky"


@pytest.fixture
def hello(s3, bucket):
    put = s3.put_object(Bucket=bucket, Key="docs/hello.txt", Body=HELLO, ContentType="text/plain", Metadata={"owner": "me"})
    return bucket, put


def test_put_object_returns_md5_etag(hello):
    _, put = hello
    assert put["ETag"] == md5_etag(HELLO)


def test_head_object(s3, hello):
    bucket, _ = hello
    head = s3.head_object(Bucket=bucket, Key="docs/hello.txt")
    assert (head["ContentLength"], head["ContentType"], head["ETag"], head["Metadata"]) == (
        13,
        "text/plain",
        md5_etag(HELLO),
        {"owner": "me"},
    )


def test_get_object(s3, hello):
    bucket, _ = hello
    assert s3.get_object(Bucket=bucket, Key="docs/hello.txt")["Body"].read() == HELLO


def test_get_object_with_range(s3, hello):
    bucket, _ = hello
    got = s3.get_object(Bucket=bucket, Key="docs/hello.txt", Range="bytes=6-9")
    assert got["ResponseMetadata"]["HTTPStatusCode"] == 206
    assert got["ContentRange"] == "bytes 6-9/13"
    assert got["Body"].read() == b"blue"


def test_range_past_the_end_is_416(s3, hello):
    bucket, _ = hello
    assert error_of(s3.get_object, Bucket=bucket, Key="docs/hello.txt", Range="bytes=99-") == (416, "InvalidRange")


def test_missing_key_is_404(s3, bucket):
    assert error_of(s3.get_object, Bucket=bucket, Key="nope") == (404, "NoSuchKey")


def test_missing_bucket_is_404(s3):
    assert error_of(s3.put_object, Bucket="no-such-bucket", Key="k", Body=b"x") == (404, "NoSuchBucket")


def test_if_none_match_is_304(s3, hello):
    bucket, _ = hello
    status, _ = error_of(s3.get_object, Bucket=bucket, Key="docs/hello.txt", IfNoneMatch=md5_etag(HELLO))
    assert status == 304


@pytest.fixture
def logs(s3, bucket):
    for i in range(1, 6):
        s3.put_object(Bucket=bucket, Key=f"logs/{i}", Body=HELLO)
    s3.put_object(Bucket=bucket, Key="docs/hello.txt", Body=HELLO)
    return bucket


def test_list_objects_v2_with_prefix(s3, logs):
    got = s3.list_objects_v2(Bucket=logs, Prefix="logs/")
    assert [o["Key"] for o in got["Contents"]] == [f"logs/{i}" for i in range(1, 6)]


def test_list_objects_v2_fetch_owner(s3, logs):
    got = s3.list_objects_v2(Bucket=logs, Prefix="logs/1", FetchOwner=True)
    assert got["Contents"][0]["Owner"]["ID"] == "anonymous"


def test_list_objects_v2_follows_continuation_token(s3, logs):
    first = s3.list_objects_v2(Bucket=logs, Prefix="logs/", MaxKeys=2)
    assert [o["Key"] for o in first["Contents"]] == ["logs/1", "logs/2"]
    assert first["IsTruncated"] is True
    second = s3.list_objects_v2(Bucket=logs, Prefix="logs/", MaxKeys=2, ContinuationToken=first["NextContinuationToken"])
    assert [o["Key"] for o in second["Contents"]] == ["logs/3", "logs/4"]


def test_list_objects_v2_delimiter_shows_folders(s3, logs):
    got = s3.list_objects_v2(Bucket=logs, Delimiter="/")
    assert [p["Prefix"] for p in got["CommonPrefixes"]] == ["docs/", "logs/"]
    assert "Contents" not in got


def test_delete_object_is_idempotent(s3, logs):
    for _ in range(2):
        assert s3.delete_object(Bucket=logs, Key="logs/1")["ResponseMetadata"]["HTTPStatusCode"] == 204
    assert error_of(s3.head_object, Bucket=logs, Key="logs/1")[0] == 404


def test_upload_and_download_file_round_trip(s3, bucket, tmp_path):
    src, dst = tmp_path / "src", tmp_path / "dst"
    src.write_bytes(HELLO)
    s3.upload_file(str(src), bucket, "cp.txt")
    s3.download_file(bucket, "cp.txt", str(dst))
    assert dst.read_bytes() == HELLO


def test_multipart_is_a_clear_501_and_leaves_object_untouched(s3, bucket):
    s3.put_object(Bucket=bucket, Key="cp.txt", Body=HELLO)
    assert error_of(s3.create_multipart_upload, Bucket=bucket, Key="cp.txt") == (501, "NotImplemented")
    assert s3.get_object(Bucket=bucket, Key="cp.txt")["Body"].read() == HELLO
