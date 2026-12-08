package main

import (
	"os"
	"path/filepath"
)

// atomicWriteFile writes data to path crash-safely: it writes a temp file in
// the SAME directory, then renames it over path. rename(2) is atomic on a
// single filesystem, so a concurrent reader — or the next process after a crash
// — sees either the old file whole or the new file whole, never a half-written
// or zero-length one. That is the failure a plain os.WriteFile has: it
// truncates path to zero and then writes, so a crash mid-write leaves the file
// truncated or partial (the bug this fixes for roster.json / notes.json /
// run.json).
//
// The temp file is created with a leading-dot, ".tmp"-suffixed name distinct
// from any real state file, so an orphan left by an interrupted write is never
// mistaken for data by a reader and is cleaned up on the next successful write
// of the same path; on any error here the temp is removed. perm is applied to
// the final file (os.CreateTemp makes it 0600, which is usually not what the
// caller wants).
//
// This is the temp-file + rename pattern gates.go's writeGate established; the
// JSON state-save paths now share this one implementation rather than each
// re-rolling it.
func atomicWriteFile(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return err
	}
	if err := os.Chmod(tmpName, perm); err != nil {
		os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		os.Remove(tmpName)
		return err
	}
	return nil
}
