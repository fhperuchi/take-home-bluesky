package store

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"time"
)

// Object file: [ object bytes ][ JSON Meta ][ length (4) | CRC32C (4) | magic (8) ]
// Metadata goes last because the hashes are only known after streaming the body.
const (
	trailerSize = 16
	magic       = "BSKYOBJ1"
)

var ErrCorrupt = errors.New("stored object is corrupt")

var castagnoli = crc32.MakeTable(crc32.Castagnoli)

// Checksum is an S3 checksum sent by the client and verified by us.
type Checksum struct {
	Algorithm string // e.g. "CRC32"
	Value     string // base64
}

// Meta is the metadata saved in the footer at the end of each object file.
type Meta struct {
	Key      string
	Size     int64
	MD5      string // hex; the ETag without quotes
	CRC32C   uint32 // of the object bytes
	Checksum *Checksum
	Modified time.Time
	Headers  map[string]string
	UserMeta map[string]string
	Owner    string `json:",omitempty"` // empty in objects written before owners were stored
}

func writeFooter(w io.Writer, m Meta) error {
	footer, err := json.Marshal(m)
	if err != nil {
		return err
	}
	var trailer [trailerSize]byte
	binary.BigEndian.PutUint32(trailer[0:], uint32(len(footer)))
	binary.BigEndian.PutUint32(trailer[4:], crc32.Checksum(footer, castagnoli))
	copy(trailer[8:], magic)
	_, err = w.Write(append(footer, trailer[:]...))
	return err
}

func readFooter(f *os.File) (Meta, error) {
	info, err := f.Stat()
	if err != nil {
		return Meta{}, err
	}
	beforeTrailer := info.Size() - trailerSize
	if beforeTrailer < 0 {
		return Meta{}, fmt.Errorf("%w: too short for a trailer", ErrCorrupt)
	}
	var trailer [trailerSize]byte
	if _, err := f.ReadAt(trailer[:], beforeTrailer); err != nil {
		return Meta{}, fmt.Errorf("read trailer: %w", err)
	}
	if string(trailer[8:]) != magic {
		return Meta{}, fmt.Errorf("%w: bad magic", ErrCorrupt)
	}
	footerLen := int64(binary.BigEndian.Uint32(trailer[0:]))
	if footerLen > beforeTrailer {
		return Meta{}, fmt.Errorf("%w: footer longer than file", ErrCorrupt)
	}
	footer := make([]byte, footerLen)
	if _, err := f.ReadAt(footer, beforeTrailer-footerLen); err != nil {
		return Meta{}, fmt.Errorf("read footer: %w", err)
	}
	if crc32.Checksum(footer, castagnoli) != binary.BigEndian.Uint32(trailer[4:]) {
		return Meta{}, fmt.Errorf("%w: footer checksum mismatch", ErrCorrupt)
	}
	var m Meta
	if err := json.Unmarshal(footer, &m); err != nil {
		return Meta{}, fmt.Errorf("%w: %v", ErrCorrupt, err)
	}
	if m.Size != beforeTrailer-footerLen {
		return Meta{}, fmt.Errorf("%w: size is %d, footer says %d", ErrCorrupt, beforeTrailer-footerLen, m.Size)
	}
	return m, nil
}
