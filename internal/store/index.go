package store

import (
	"slices"
	"sort"
	"strings"
	"time"
)

// Entry is one object in the in-memory index, with what a listing needs.
type Entry struct {
	Key, MD5, Owner string
	Size            int64
	Modified        time.Time
}

func (m Meta) entry() Entry {
	return Entry{Key: m.Key, MD5: m.MD5, Owner: m.Owner, Size: m.Size, Modified: m.Modified}
}

// ListInput selects one page of a listing.
type ListInput struct {
	Prefix, Delimiter string
	After             string // start after this key
	AfterIsPrefix     bool   // After is a common prefix: skip every key under it
	Max               int
}

// ListResult is one page of a listing.
type ListResult struct {
	Entries      []Entry
	Prefixes     []string // keys grouped by Delimiter
	Truncated    bool
	Last         string // where the next page starts
	LastIsPrefix bool
}

// find returns key's position in the sorted entries and true, or, if key is
// missing, the position it would take and false.
func find(entries []Entry, key string) (int, bool) {
	return slices.BinarySearchFunc(entries, key, func(e Entry, key string) int {
		return strings.Compare(e.Key, key)
	})
}

func (s *Store) indexPut(bucket string, e Entry) {
	s.indexMu.Lock()
	defer s.indexMu.Unlock()
	entries := s.index[bucket]
	if i, found := find(entries, e.Key); found {
		entries[i] = e
	} else {
		s.index[bucket] = slices.Insert(entries, i, e)
	}
}

func (s *Store) indexRemove(bucket, key string) {
	s.indexMu.Lock()
	defer s.indexMu.Unlock()
	entries := s.index[bucket]
	if i, found := find(entries, key); found {
		s.index[bucket] = slices.Delete(entries, i, i+1)
	}
}

// List returns one page in UTF-8 byte order. Pass Last back as After for the next.
func (s *Store) List(bucket string, in ListInput) (ListResult, error) {
	s.indexMu.RLock()
	defer s.indexMu.RUnlock()
	entries, ok := s.index[bucket]
	if !ok {
		return ListResult{}, ErrNoSuchBucket
	}
	var res ListResult
	if in.Max <= 0 {
		return res, nil
	}

	i, _ := find(entries, in.Prefix)
	if in.AfterIsPrefix {
		i = max(i, afterPrefix(entries, in.After))
	} else if in.After != "" {
		j, found := find(entries, in.After)
		if found {
			j++
		}
		i = max(i, j)
	}

	for count := 0; i < len(entries) && strings.HasPrefix(entries[i].Key, in.Prefix); count++ {
		if count == in.Max {
			res.Truncated = true
			break
		}
		key := entries[i].Key
		if group, ok := commonPrefix(key, in.Prefix, in.Delimiter); ok {
			res.Prefixes = append(res.Prefixes, group)
			res.Last, res.LastIsPrefix = group, true
			i = afterPrefix(entries, group)
			continue
		}
		res.Entries = append(res.Entries, entries[i])
		res.Last, res.LastIsPrefix = key, false
		i++
	}
	return res, nil
}

// commonPrefix returns the part of key up to the first delimiter after prefix.
func commonPrefix(key, prefix, delimiter string) (string, bool) {
	if delimiter == "" {
		return "", false
	}
	i := strings.Index(key[len(prefix):], delimiter)
	if i < 0 {
		return "", false
	}
	return key[:len(prefix)+i+len(delimiter)], true
}

// afterPrefix finds the first entry sorted after every key starting with p.
func afterPrefix(entries []Entry, p string) int {
	return sort.Search(len(entries), func(i int) bool {
		return entries[i].Key > p && !strings.HasPrefix(entries[i].Key, p)
	})
}
