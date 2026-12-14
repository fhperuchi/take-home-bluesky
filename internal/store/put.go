package store

import (
	"crypto/md5"
	"encoding/hex"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"time"
)

const bufferSize = 256 << 10

type PutInput struct {
	Bucket, Key       string
	Body              io.Reader
	Size              int64 // declared length; the body must match it
	Headers, UserMeta map[string]string
	// Finalize verifies the client's checksums after the body is read. An error
	// aborts the PUT.
	Finalize func(md5 []byte) (*Checksum, error)
}

// BodyError means reading from the client failed, not the disk.
type BodyError struct{ Err error }

func (e *BodyError) Error() string { return "read body: " + e.Err.Error() }
func (e *BodyError) Unwrap() error { return e.Err }

// Put returns nil only once the object would survive a crash.
func (s *Store) Put(in PutInput) (Meta, error) {
	if s.writesDisabled.Load() {
		return Meta{}, ErrWritesDisabled
	}
	if !s.BucketExists(in.Bucket) {
		return Meta{}, ErrNoSuchBucket
	}
	if err := s.checkSpace(in.Size); err != nil {
		return Meta{}, err
	}
	tmp, err := os.CreateTemp(filepath.Join(s.dir, "tmp"), "put-*")
	if err != nil {
		return Meta{}, diskError("create temp file", err)
	}
	committed := false
	defer func() {
		tmp.Close()
		if !committed {
			os.Remove(tmp.Name())
		}
	}()

	meta, err := s.writeObject(tmp, in)
	if err != nil {
		return Meta{}, err
	}
	committed, err = s.commit(tmp.Name(), in.Bucket, meta)
	return meta, err
}

// writeObject holds no locks, so a slow client cannot block anyone else.
func (s *Store) writeObject(tmp *os.File, in PutInput) (Meta, error) {
	var (
		buf  = make([]byte, bufferSize)
		md5h = md5.New()
		crc  uint32
		size int64
	)
	for {
		n, readErr := in.Body.Read(buf)
		size += int64(n)
		if size > in.Size {
			return Meta{}, ErrIncompleteBody
		}
		md5h.Write(buf[:n])
		crc = crc32.Update(crc, castagnoli, buf[:n])
		if _, err := s.fs.write(tmp, buf[:n]); err != nil {
			return Meta{}, diskError("write object", err)
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return Meta{}, &BodyError{readErr}
		}
	}
	if size != in.Size {
		return Meta{}, ErrIncompleteBody
	}

	sum := md5h.Sum(nil)
	var checksum *Checksum
	if in.Finalize != nil {
		var err error
		if checksum, err = in.Finalize(sum); err != nil {
			return Meta{}, err
		}
	}
	meta := Meta{
		Key:      in.Key,
		Size:     size,
		MD5:      hex.EncodeToString(sum),
		CRC32C:   crc,
		Checksum: checksum,
		Modified: time.Now().UTC().Truncate(time.Millisecond),
		Headers:  in.Headers,
		UserMeta: in.UserMeta,
	}
	if err := writeFooter(tmp, meta); err != nil {
		return Meta{}, diskError("write footer", err)
	}
	// Must come before the rename, or a power cut could commit missing bytes.
	if err := s.fs.syncFile(tmp); err != nil {
		return Meta{}, diskError("fsync object", err)
	}
	return meta, nil
}

// commit can return renamed=true with an error: the folder fsync may fail.
func (s *Store) commit(tmpPath, bucket string, meta Meta) (renamed bool, err error) {
	mu := s.stripe(bucket, meta.Key)
	mu.Lock()
	defer mu.Unlock()
	if s.writesDisabled.Load() {
		return false, ErrWritesDisabled
	}
	if err := s.fs.rename(tmpPath, s.objectPath(bucket, meta.Key)); err != nil {
		return false, diskError("commit", err)
	}
	// Readers wait on the lock until the rename is durable.
	err = s.syncDir(s.bucketDir(bucket))
	s.indexPut(bucket, Entry{Key: meta.Key, MD5: meta.MD5, Size: meta.Size, Modified: meta.Modified})
	return true, err
}
