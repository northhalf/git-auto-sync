//go:build !production

package main

import (
	"io/fs"
	"testing/fstest"
)

var assets fs.FS = fstest.MapFS{
	"index.html": &fstest.MapFile{Data: []byte("<!doctype html><html><body>dev</body></html>")},
}
