package store

import (
	"bytes"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"math"
	"os"
	"strings"
	"testing"
)

func quiet() Options { return Options{Log: slog.New(slog.DiscardHandler)} }

// newStore opens a store in a temp folder with one bucket, "b".
func newStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(t.TempDir(), quiet())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if err := s.CreateBucket("b"); !errors.Is(err, ErrInvalidBucketName) {
		t.Fatalf("one-letter bucket: got %v", err)
	}
	if err := s.CreateBucket("bkt"); err != nil {
		t.Fatal(err)
	}
	return s
}

func put(t *testing.T, s *Store, key, data string) Meta {
	t.Helper()
	m, err := s.Put(PutInput{Bucket: "bkt", Key: key, Body: strings.NewReader(data), Size: int64(len(data))})
	if err != nil {
		t.Fatalf("put %q: %v", key, err)
	}
	return m
}

func readAll(t *testing.T, o *Object) string {
	t.Helper()
	var buf bytes.Buffer
	if err := o.Stream(&buf, 0, o.Meta().Size); err != nil {
		t.Fatal(err)
	}
	return buf.String()
}

func get(t *testing.T, s *Store, key string) string {
	t.Helper()
	o, err := s.Get("bkt", key)
	if err != nil {
		t.Fatalf("get %q: %v", key, err)
	}
	defer o.Close()
	return readAll(t, o)
}

func TestPutGetRoundTrip(t *testing.T) {
	s := newStore(t)
	for _, size := range []int{0, 1, 5<<20 + 3} {
		data := strings.Repeat("x", size)
		m := put(t, s, "k", data)
		sum := md5.Sum([]byte(data))
		if m.MD5 != hex.EncodeToString(sum[:]) || m.Size != int64(size) {
			t.Errorf("size %d: wrong metadata %+v", size, m)
		}
		if get(t, s, "k") != data {
			t.Errorf("size %d: data differs", size)
		}
	}
}

func TestStreamRange(t *testing.T) {
	s := newStore(t)
	put(t, s, "k", "0123456789")
	o, err := s.Get("bkt", "k")
	if err != nil {
		t.Fatal(err)
	}
	defer o.Close()
	var buf bytes.Buffer
	if err := o.Stream(&buf, 3, 4); err != nil || buf.String() != "3456" {
		t.Errorf("got %q, %v", buf.String(), err)
	}
}

func TestOverwriteKeepsOpenReaderStable(t *testing.T) {
	s := newStore(t)
	put(t, s, "k", "old")
	o, err := s.Get("bkt", "k")
	if err != nil {
		t.Fatal(err)
	}
	defer o.Close()
	put(t, s, "k", "new and longer")
	if err := s.Delete("bkt", "k"); err != nil {
		t.Fatal(err)
	}
	if got := readAll(t, o); got != "old" {
		t.Errorf("open reader saw %q, want old", got)
	}
}

func TestDeleteIsIdempotent(t *testing.T) {
	s := newStore(t)
	put(t, s, "k", "data")
	for range 2 {
		if err := s.Delete("bkt", "k"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Get("bkt", "k"); !errors.Is(err, ErrNoSuchKey) {
		t.Errorf("got %v, want ErrNoSuchKey", err)
	}
}

func TestSecondOpenIsLocked(t *testing.T) {
	s := newStore(t)
	if _, err := Open(s.dir, quiet()); !errors.Is(err, ErrLocked) {
		t.Errorf("got %v, want ErrLocked", err)
	}
}

func TestBuckets(t *testing.T) {
	s := newStore(t)
	if err := s.CreateBucket("bkt"); !errors.Is(err, ErrBucketExists) {
		t.Errorf("second create: got %v", err)
	}
	for _, bad := range []string{"", "ab", "Upper", "a/b", "..", "a..b", "-ab", strings.Repeat("a", 64)} {
		if err := s.CreateBucket(bad); !errors.Is(err, ErrInvalidBucketName) {
			t.Errorf("create %q: got %v", bad, err)
		}
	}
	if !s.BucketExists("bkt") || s.BucketExists("nope") {
		t.Error("BucketExists is wrong")
	}
}

func TestMissingBucket(t *testing.T) {
	s := newStore(t)
	_, putErr := s.Put(PutInput{Bucket: "nope", Key: "k", Body: strings.NewReader("")})
	_, getErr := s.Get("nope", "k")
	_, listErr := s.List("nope", ListInput{Max: 1})
	for op, err := range map[string]error{
		"put": putErr, "get": getErr, "list": listErr, "delete": s.Delete("nope", "k"),
	} {
		if !errors.Is(err, ErrNoSuchBucket) {
			t.Errorf("%s: got %v, want ErrNoSuchBucket", op, err)
		}
	}
}

func TestNoSpace(t *testing.T) {
	s := newStore(t)
	s.opt.MinFree = math.MaxUint64
	_, err := s.Put(PutInput{Bucket: "bkt", Key: "k", Body: strings.NewReader("x"), Size: 1})
	if !errors.Is(err, ErrNoSpace) {
		t.Errorf("got %v, want ErrNoSpace", err)
	}
}

func TestStreamDetectsBitRot(t *testing.T) {
	s := newStore(t)
	data := strings.Repeat("x", 1<<20)
	put(t, s, "k", data)
	f, err := os.OpenFile(s.objectPath("bkt", "k"), os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt([]byte("y"), 10); err != nil {
		t.Fatal(err)
	}
	f.Close()

	o, err := s.Get("bkt", "k")
	if err != nil {
		t.Fatal(err)
	}
	defer o.Close()
	var sent countingWriter
	if err := o.Stream(&sent, 0, int64(len(data))); !errors.Is(err, ErrCorrupt) {
		t.Errorf("got %v, want ErrCorrupt", err)
	}
	// The client must be able to tell: it may never receive the full length.
	if int(sent) >= len(data) {
		t.Errorf("sent all %d bytes of a corrupt object", sent)
	}
}

type countingWriter int

func (c *countingWriter) Write(p []byte) (int, error) {
	*c += countingWriter(len(p))
	return len(p), nil
}

var _ io.Writer = (*countingWriter)(nil)
