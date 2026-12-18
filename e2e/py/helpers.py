"""Small helpers shared by the test files."""
import hashlib

from botocore.exceptions import ClientError


def md5_etag(body: bytes) -> str:
    return f'"{hashlib.md5(body).hexdigest()}"'


def error_of(call, **kwargs):
    """Run a call that must fail; return (HTTP status, S3 error code)."""
    try:
        call(**kwargs)
    except ClientError as e:
        return e.response["ResponseMetadata"]["HTTPStatusCode"], e.response["Error"]["Code"]
    raise AssertionError(f"{call.__name__} succeeded but should have failed")
