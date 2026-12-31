// Package safefile makes files that are still there, and whole, after a power cut. Without a sync, Linux
// can keep new data in memory for half a minute, and a renamed file can come back empty.
package safefile

import (
	"errors"
	"os"
	"path/filepath"
)

// Sync puts a file on the disk, or the names in a folder.
func Sync(path string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(file.Sync(), file.Close())
}

// Rename gives a complete file its name. After a power cut there is the old file or the whole new one.
func Rename(from, to string) error {
	if err := Sync(from); err != nil {
		return err
	}
	if err := os.Rename(from, to); err != nil {
		return err
	}
	return Sync(filepath.Dir(to))
}

// Replace writes a small file like Rename does.
func Replace(path string, data []byte, mode os.FileMode) error {
	if err := os.WriteFile(path+".new", data, mode); err != nil {
		return err
	}
	return Rename(path+".new", path)
}
