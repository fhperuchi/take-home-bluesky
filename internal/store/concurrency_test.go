package store

import (
	"crypto/md5"
	"encoding/hex"
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"sync"
	"testing"
)

// Many clients hammer a few keys. Every read must return one whole version, and
// afterwards the index must agree with the disk.
func TestConcurrentMixedOps(t *testing.T) {
	s := newStore(t)
	key := func() string { return fmt.Sprintf("k%d", rand.IntN(8)) }
	var wg sync.WaitGroup
	for worker := range 32 {
		wg.Go(func() {
			for i := range 30 {
				var err error
				switch k := key(); rand.IntN(6) {
				case 0, 1:
					data := strings.Repeat(fmt.Sprintf("%d-%d|", worker, i), rand.IntN(60_000))
					_, err = s.Put(PutInput{Bucket: "bkt", Key: k, Body: strings.NewReader(data), Size: int64(len(data))})
				case 2:
					err = s.Delete("bkt", k)
				case 3:
					_, err = s.List("bkt", ListInput{Max: 1000})
				default:
					err = checkWhole(s, k)
				}
				if err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()

	listed := map[string]string{}
	for _, e := range list(t, s, ListInput{Max: 1000}).Entries {
		listed[e.Key] = e.MD5
	}
	for i := range 8 {
		k := fmt.Sprintf("k%d", i)
		o, err := s.Get("bkt", k)
		if errors.Is(err, ErrNoSuchKey) {
			if _, ok := listed[k]; ok {
				t.Errorf("%s is listed but missing", k)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if listed[k] != o.Meta().MD5 {
			t.Errorf("%s: listing says %q, disk says %q", k, listed[k], o.Meta().MD5)
		}
		o.Close()
	}
	if n := tmpFiles(t, s); n != 0 {
		t.Errorf("%d temp files left behind", n)
	}
}

func checkWhole(s *Store, key string) error {
	o, err := s.Get("bkt", key)
	if errors.Is(err, ErrNoSuchKey) {
		return nil
	}
	if err != nil {
		return err
	}
	defer o.Close()
	h := md5.New()
	if err := o.Stream(h, 0, o.Meta().Size); err != nil {
		return err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != o.Meta().MD5 {
		return fmt.Errorf("%s: read a mix of versions", key)
	}
	return nil
}
