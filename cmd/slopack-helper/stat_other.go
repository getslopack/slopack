//go:build !unix

package main

import "io/fs"

type fileID struct{}

type stat struct {
	uid, gid int
	nlink    uint64
	id       fileID
}

// statOf knows no owners or links: the helper runs on Linux only, and this
// lets slopack build and test everywhere.
func statOf(fs.FileInfo) stat { return stat{nlink: 1} }
