package s3api

import (
	"bytes"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"hash"
	"hash/crc32"
	"hash/crc64"
	"net/http"
	"strings"

	"bskystore/internal/store"
)

const checksumPrefix = "X-Amz-Checksum-"

var algorithms = map[string]func() hash.Hash{
	"CRC32":     func() hash.Hash { return crc32.NewIEEE() },
	"CRC32C":    func() hash.Hash { return crc32.New(crc32.MakeTable(crc32.Castagnoli)) },
	"CRC64NVME": func() hash.Hash { return crc64.New(crc64.MakeTable(0x9a6c9329ac4bc9b5)) },
	"SHA1":      sha1.New,
	"SHA256":    sha256.New,
}

// verifier checks a body against whatever checksums the client sent.
type verifier struct {
	contentMD5 []byte

	contentSHA hash.Hash // nil unless x-amz-content-sha256 holds a real hash
	wantSHA    string

	algorithm string // empty if the client sent no x-amz-checksum-*
	sum       hash.Hash
	want      string // empty if the value comes in a trailer
}

func newVerifier(h http.Header) (*verifier, error) {
	v := &verifier{}
	if s := h.Get("Content-MD5"); s != "" {
		raw, err := base64.StdEncoding.DecodeString(s)
		if err != nil || len(raw) != 16 {
			return nil, badRequest("InvalidDigest", "The Content-MD5 you specified is not valid.")
		}
		v.contentMD5 = raw
	}
	if s := h.Get("X-Amz-Content-Sha256"); len(s) == 64 {
		v.contentSHA, v.wantSHA = sha256.New(), strings.ToLower(s)
	}
	for name := range h {
		if alg, ok := strings.CutPrefix(name, checksumPrefix); ok && alg != "Type" && alg != "Algorithm" {
			if err := v.use(alg, h.Get(name)); err != nil {
				return nil, err
			}
		}
	}
	if trailer := http.CanonicalHeaderKey(h.Get("X-Amz-Trailer")); trailer != "" {
		alg, ok := strings.CutPrefix(trailer, checksumPrefix)
		if !ok {
			return nil, notImplemented("trailer " + trailer)
		}
		if err := v.use(alg, ""); err != nil {
			return nil, err
		}
	}
	if h.Get("X-Amz-Sdk-Checksum-Algorithm") != "" && v.algorithm == "" {
		return nil, badRequest("InvalidRequest", "A checksum algorithm was given without a checksum.")
	}
	return v, nil
}

func (v *verifier) use(alg, want string) error {
	alg = strings.ToUpper(alg)
	newHash, ok := algorithms[alg]
	if !ok {
		return notImplemented("checksum algorithm " + alg)
	}
	if v.algorithm != "" {
		return badRequest("InvalidRequest", "Expecting a single x-amz-checksum- header.")
	}
	v.algorithm, v.sum, v.want = alg, newHash(), want
	return nil
}

func (v *verifier) Write(p []byte) (int, error) {
	if v.contentSHA != nil {
		v.contentSHA.Write(p)
	}
	if v.sum != nil {
		v.sum.Write(p)
	}
	return len(p), nil
}

func (v *verifier) Finalize(md5 []byte, trailers http.Header) (*store.Checksum, error) {
	if v.contentMD5 != nil && !bytes.Equal(v.contentMD5, md5) {
		return nil, badRequest("BadDigest", "The Content-MD5 you specified did not match what we received.")
	}
	if v.contentSHA != nil && hex.EncodeToString(v.contentSHA.Sum(nil)) != v.wantSHA {
		return nil, badRequest("XAmzContentSHA256Mismatch", "The provided x-amz-content-sha256 header does not match what was computed.")
	}
	if v.algorithm == "" {
		return nil, nil
	}
	want := v.want
	if want == "" {
		if want = trailers.Get(checksumPrefix + v.algorithm); want == "" {
			return nil, badRequest("MalformedTrailerError", "The checksum trailer is missing.")
		}
	}
	got := base64.StdEncoding.EncodeToString(v.sum.Sum(nil))
	if got != want {
		return nil, badRequest("BadDigest", "The "+v.algorithm+" you specified did not match the calculated checksum.")
	}
	return &store.Checksum{Algorithm: v.algorithm, Value: got}, nil
}
