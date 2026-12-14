package store

import "os"

// fsOps lets tests make individual disk operations fail.
type fsOps struct {
	write    func(f *os.File, p []byte) (int, error)
	syncFile func(f *os.File) error
	rename   func(from, to string) error
	syncDir  func(path string) error
}

var realFS = fsOps{
	write:    (*os.File).Write,
	syncFile: (*os.File).Sync,
	rename:   os.Rename,
	// A rename or unlink is only durable once its folder is synced.
	syncDir: func(path string) error {
		d, err := os.Open(path)
		if err != nil {
			return err
		}
		defer d.Close()
		return d.Sync()
	},
}
