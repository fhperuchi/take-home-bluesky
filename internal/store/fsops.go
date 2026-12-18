package store

import "os"

// fsOps lets tests make individual disk operations fail.
type fsOps struct {
	write    func(f *os.File, p []byte) (int, error)
	syncFile func(f *os.File) error
	rename   func(from, to string) error
	openDir  func(path string) (*os.File, error)
	syncDir  func(d *os.File) error
}

var realFS = fsOps{
	write:    (*os.File).Write,
	syncFile: (*os.File).Sync,
	rename:   os.Rename,
	openDir:  os.Open,
	// A rename or unlink is only durable once its folder is synced.
	syncDir: (*os.File).Sync,
}
