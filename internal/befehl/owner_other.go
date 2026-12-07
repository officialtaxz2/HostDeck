//go:build !unix

package befehl

import "io/fs"

func checkOwner(fs.FileInfo) error { return nil }
