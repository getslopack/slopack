//go:build unix

package main

import (
	"io/fs"
	"syscall"
)

type fileID struct{ dev, ino uint64 }

type stat struct {
	uid, gid int
	nlink    uint64
	id       fileID
}

func statOf(info fs.FileInfo) stat {
	s, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return stat{nlink: 1}
	}
	return stat{uid: int(s.Uid), gid: int(s.Gid), nlink: uint64(s.Nlink), id: fileID{uint64(s.Dev), uint64(s.Ino)}} //nolint:unconvert // the field types differ between systems
}
