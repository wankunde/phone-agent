package app

import (
	"os"
	"path/filepath"
)

func filepathIsAbs(path string) bool       { return filepath.IsAbs(path) }
func realPath(path string) (string, error) { return filepath.EvalSymlinks(path) }
func osStat(path string) (os.FileInfo, error) {
	return os.Stat(path)
}
func baseName(path string) string     { return filepath.Base(path) }
func joinPath(parts ...string) string { return filepath.Join(parts...) }
