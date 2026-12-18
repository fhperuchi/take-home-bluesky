"""The README's promise under kill -9: a 200 on PUT survives a crash, and an interrupted PUT leaves nothing behind."""
import http.client
import os
import time

from helpers import error_of, md5_etag


def test_acknowledged_objects_survive_kill9(own_server):
    s3 = own_server.client()
    s3.create_bucket(Bucket="durable")
    objects = {f"obj/{i:02}": os.urandom(1024 * i + 1) for i in range(20)}
    for key, body in objects.items():
        s3.put_object(Bucket="durable", Key=key, Body=body, Metadata={"n": key[-2:]})

    own_server.restart_after_kill9()

    listed = s3.list_objects_v2(Bucket="durable", Prefix="obj/")
    assert [o["Key"] for o in listed["Contents"]] == sorted(objects)
    for key, body in objects.items():
        got = s3.get_object(Bucket="durable", Key=key)
        assert got["ETag"] == md5_etag(body)
        assert got["Metadata"] == {"n": key[-2:]}
        assert got["Body"].read() == body


def test_acknowledged_overwrite_and_delete_survive_kill9(own_server):
    s3 = own_server.client()
    s3.create_bucket(Bucket="durable")
    s3.put_object(Bucket="durable", Key="k", Body=b"old")
    s3.put_object(Bucket="durable", Key="k", Body=b"new")
    s3.put_object(Bucket="durable", Key="gone", Body=b"x")
    s3.delete_object(Bucket="durable", Key="gone")

    own_server.restart_after_kill9()

    assert s3.get_object(Bucket="durable", Key="k")["Body"].read() == b"new"
    assert error_of(s3.head_object, Bucket="durable", Key="gone")[0] == 404


def test_interrupted_put_leaves_no_partial_object(own_server):
    s3 = own_server.client()
    s3.create_bucket(Bucket="durable")
    s3.put_object(Bucket="durable", Key="k", Body=b"committed")

    # Start a 4 MiB overwrite, send half of it, then kill the server mid-upload.
    size = 4 << 20
    conn = http.client.HTTPConnection("127.0.0.1", own_server.port, timeout=10)
    conn.putrequest("PUT", "/durable/k")
    conn.putheader("Content-Length", str(size))
    conn.putheader("Content-Type", "application/octet-stream")
    conn.endheaders()
    conn.send(os.urandom(size // 2))
    tmp = own_server.data / "tmp"
    deadline = time.monotonic() + 5
    while not any(tmp.iterdir()) and time.monotonic() < deadline:
        time.sleep(0.02)
    assert any(tmp.iterdir()), "the upload never reached the server's tmp folder"

    own_server.restart_after_kill9()
    conn.close()

    assert s3.get_object(Bucket="durable", Key="k")["Body"].read() == b"committed"
    assert [o["Key"] for o in s3.list_objects_v2(Bucket="durable")["Contents"]] == ["k"]
    assert list(tmp.iterdir()) == [], "recovery should clear unacknowledged uploads"


def test_bucket_survives_kill9_when_empty(own_server):
    s3 = own_server.client()
    s3.create_bucket(Bucket="empty")
    own_server.restart_after_kill9()
    assert s3.head_bucket(Bucket="empty")["ResponseMetadata"]["HTTPStatusCode"] == 200
    assert s3.list_objects_v2(Bucket="empty")["KeyCount"] == 0
