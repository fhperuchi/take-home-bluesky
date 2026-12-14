package store

import (
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
)

// Object is an open file, so it keeps its original bytes even if the key is
// overwritten or deleted while streaming.
type Object struct {
	f    *os.File
	meta Meta
}

func (o *Object) Meta() Meta   { return o.meta }
func (o *Object) Close() error { return o.f.Close() }

func (s *Store) Get(bucket, key string) (*Object, error) {
	if !s.BucketExists(bucket) {
		return nil, ErrNoSuchBucket
	}
	mu := s.stripe(bucket, key)
	mu.RLock()
	f, err := os.Open(s.objectPath(bucket, key))
	mu.RUnlock()
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNoSuchKey
	}
	if err != nil {
		return nil, fmt.Errorf("open object: %w", err)
	}
	meta, err := readMeta(f)
	if err != nil {
		f.Close()
		return nil, err
	}
	return &Object{f: f, meta: meta}, nil
}

// readMeta also checks that the file holds the key it is named after.
func readMeta(f *os.File) (Meta, error) {
	meta, err := readFooter(f)
	if err == nil && hashKey(meta.Key) != filepath.Base(f.Name()) {
		err = fmt.Errorf("%w: file name does not match its key", ErrCorrupt)
	}
	return meta, err
}

// Stream copies n bytes from off. For a full read, the last chunk is held back
// until the CRC32C matches, so a client never gets a complete but wrong body.
func (o *Object) Stream(w io.Writer, off, n int64) error {
	src := io.NewSectionReader(o.f, off, n)
	if off != 0 || n != o.meta.Size {
		_, err := io.CopyN(w, src, n)
		return err
	}
	buf := make([]byte, min(bufferSize, n))
	var crc uint32
	for left := n; left > 0; {
		chunk := buf[:min(int64(len(buf)), left)]
		if _, err := io.ReadFull(src, chunk); err != nil {
			return fmt.Errorf("read object: %w", err)
		}
		crc = crc32.Update(crc, castagnoli, chunk)
		left -= int64(len(chunk))
		if left == 0 && crc != o.meta.CRC32C {
			return fmt.Errorf("%w: data checksum mismatch", ErrCorrupt)
		}
		if _, err := w.Write(chunk); err != nil {
			return err
		}
	}
	return nil
}
