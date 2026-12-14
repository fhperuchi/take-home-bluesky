package store

import (
	"bytes"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func sampleMeta(size int) Meta {
	return Meta{
		Key:      "photos/ção/../a b.jpg",
		Size:     int64(size),
		MD5:      "d41d8cd98f00b204e9800998ecf8427e",
		CRC32C:   0xdeadbeef,
		Checksum: &Checksum{Algorithm: "CRC32", Value: "AAAAAA=="},
		Modified: time.Date(2026, 12, 14, 10, 11, 12, 0, time.UTC),
		Headers:  map[string]string{"Content-Type": "image/jpeg"},
		UserMeta: map[string]string{"owner": "fabio"},
	}
}

// objectFile returns the raw bytes of a valid object file.
func objectFile(t *testing.T, data []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	buf.Write(data)
	if err := writeFooter(&buf, sampleMeta(len(data))); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func readFooterOf(t *testing.T, raw []byte) (Meta, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "obj")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	return readFooter(f)
}

func TestFooterRoundTrip(t *testing.T) {
	for _, size := range []int{0, 1 << 20} {
		got, err := readFooterOf(t, objectFile(t, make([]byte, size)))
		if err != nil {
			t.Fatalf("size %d: %v", size, err)
		}
		if want := sampleMeta(size); !reflect.DeepEqual(got, want) {
			t.Errorf("size %d:\n got %+v\nwant %+v", size, got, want)
		}
	}
}

func TestFooterDetectsDamage(t *testing.T) {
	const size = 100
	damage := map[string]func(raw []byte) []byte{
		"empty file":          func([]byte) []byte { return nil },
		"last byte cut":       func(raw []byte) []byte { return raw[:len(raw)-1] },
		"footer byte flipped": func(raw []byte) []byte { raw[size+5] ^= 1; return raw },
		"wrong magic":         func(raw []byte) []byte { raw[len(raw)-1] ^= 1; return raw },
		"object byte removed": func(raw []byte) []byte { return raw[1:] },
		"footer length too large": func(raw []byte) []byte {
			binary.BigEndian.PutUint32(raw[len(raw)-trailerSize:], 1<<31)
			return raw
		},
	}
	for name, breakIt := range damage {
		t.Run(name, func(t *testing.T) {
			_, err := readFooterOf(t, breakIt(objectFile(t, make([]byte, size))))
			if !errors.Is(err, ErrCorrupt) {
				t.Errorf("got %v, want ErrCorrupt", err)
			}
		})
	}
}
