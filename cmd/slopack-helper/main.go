// Command slopack-helper copies a Docker volume to and from a tar stream,
// and checks a service over HTTP. It runs inside the helper image, with the
// volume mounted at a directory, or on the network of the service:
//
//	slopack-helper capture DIR   writes DIR as tar to stdout
//	slopack-helper restore DIR   extracts tar from stdin into the empty DIR
//	slopack-helper http URL      sends GET to URL and writes the status code
//
// It copies faithfully; slopack decides on the host what to keep.
package main

import (
	"bufio"
	"fmt"
	"os"
)

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: slopack-helper capture|restore DIR, or slopack-helper http URL")
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "capture":
		out := bufio.NewWriterSize(os.Stdout, 1<<20)
		if err = capture(os.Args[2], out); err == nil {
			err = out.Flush()
		}
	case "restore":
		err = restore(bufio.NewReaderSize(os.Stdin, 1<<20), os.Args[2])
	case "http":
		err = get(os.Args[2], os.Stdout)
	default:
		err = fmt.Errorf("unknown command %q", os.Args[1])
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "slopack-helper:", err)
		os.Exit(1)
	}
}
