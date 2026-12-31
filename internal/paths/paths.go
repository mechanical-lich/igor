// Package paths answers questions about where files are.
package paths

import (
	"os"
	"path/filepath"
)

// Within reports whether a file is in a folder, by any name either goes by.
// Asking the file system whether two folders are the same one covers symlinks
// and systems that do not tell upper case from lower.
func Within(folder, file string) bool {
	root, err := os.Stat(folder)
	if err != nil {
		return false // not made yet, so there is nothing in it
	}
	real, err := filepath.EvalSymlinks(file)
	if err != nil {
		real = file
	}
	for _, at := range []string{file, real} {
		if full, err := filepath.Abs(at); err == nil {
			at = full
		}
		for dir := filepath.Dir(at); ; dir = filepath.Dir(dir) {
			if info, err := os.Stat(dir); err == nil && os.SameFile(info, root) {
				return true
			}
			if dir == filepath.Dir(dir) {
				break
			}
		}
	}
	return false
}
