package s3api

import (
	"crypto/md5"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"testing"

	"bskystore/internal/store"
)

const sample = "123456789"

func b64(hexDigest string) string {
	raw, err := hex.DecodeString(hexDigest)
	if err != nil {
		panic(err)
	}
	return base64.StdEncoding.EncodeToString(raw)
}

// verify runs sample through a verifier built from the given headers.
func verify(headers, trailers map[string]string) (*store.Checksum, error) {
	h, tr := http.Header{}, http.Header{}
	for k, v := range headers {
		h.Set(k, v)
	}
	for k, v := range trailers {
		tr.Set(k, v)
	}
	v, err := newVerifier(h)
	if err != nil {
		return nil, err
	}
	v.Write([]byte(sample))
	sum := md5.Sum([]byte(sample))
	return v.Finalize(sum[:], tr)
}

// Published check values for the input "123456789".
var known = map[string]string{
	"CRC32":     b64("cbf43926"),
	"CRC32C":    b64("e3069283"),
	"CRC64NVME": b64("ae8b14860a799888"),
	"SHA1":      b64("f7c3bc1d808e04732adf679965ccc34ca7ae3441"),
	"SHA256":    b64("15e2b0d3c33891ebb0f1ef609ec419420c20e320ce94c65fbc8c3312448eb225"),
}

func TestKnownChecksums(t *testing.T) {
	for alg, want := range known {
		got, err := verify(map[string]string{"x-amz-checksum-" + alg: want}, nil)
		if err != nil || got == nil || *got != (store.Checksum{Algorithm: alg, Value: want}) {
			t.Errorf("%s in header: got %+v, %v", alg, got, err)
		}
		name := "x-amz-checksum-" + alg
		got, err = verify(map[string]string{"x-amz-trailer": name}, map[string]string{name: want})
		if err != nil || got == nil || got.Value != want {
			t.Errorf("%s in trailer: got %+v, %v", alg, got, err)
		}
	}
}

func TestNoChecksumIsFine(t *testing.T) {
	got, err := verify(map[string]string{"x-amz-content-sha256": "UNSIGNED-PAYLOAD"}, nil)
	if got != nil || err != nil {
		t.Errorf("got %+v, %v", got, err)
	}
}

func TestChecksumErrors(t *testing.T) {
	wrongCRC := b64("00000000")
	cases := []struct {
		name              string
		headers, trailers map[string]string
		code              string
	}{
		{"wrong checksum", map[string]string{"x-amz-checksum-crc32": wrongCRC}, nil, "BadDigest"},
		{"wrong trailer", map[string]string{"x-amz-trailer": "x-amz-checksum-crc32"}, map[string]string{"x-amz-checksum-crc32": wrongCRC}, "BadDigest"},
		{"missing trailer", map[string]string{"x-amz-trailer": "x-amz-checksum-crc32"}, nil, "MalformedTrailerError"},
		{"wrong Content-MD5", map[string]string{"Content-MD5": b64("00000000000000000000000000000000")}, nil, "BadDigest"},
		{"malformed Content-MD5", map[string]string{"Content-MD5": "nope"}, nil, "InvalidDigest"},
		{"wrong content hash", map[string]string{"x-amz-content-sha256": hex.EncodeToString(make([]byte, 32))}, nil, "XAmzContentSHA256Mismatch"},
		{"unknown algorithm", map[string]string{"x-amz-checksum-foo9": "AAAA"}, nil, "NotImplemented"},
		{"two algorithms", map[string]string{"x-amz-checksum-crc32": known["CRC32"], "x-amz-checksum-sha1": known["SHA1"]}, nil, "InvalidRequest"},
		{"algorithm without value", map[string]string{"x-amz-sdk-checksum-algorithm": "CRC32"}, nil, "InvalidRequest"},
	}
	for _, c := range cases {
		_, err := verify(c.headers, c.trailers)
		var api *apiError
		if !errors.As(err, &api) || api.Code != c.code {
			t.Errorf("%s: got %v, want %s", c.name, err, c.code)
		}
	}
}
