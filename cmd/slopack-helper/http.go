package main

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
)

// get sends GET to an http URL, without following redirects, and writes the
// status code of the response.
func get(rawURL string, out io.Writer) error {
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != "http" || u.Host == "" {
		return fmt.Errorf("not an http URL: %q", rawURL)
	}
	client := &http.Client{
		Timeout:       10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Get(u.String())
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	_ = resp.Body.Close()
	_, err = fmt.Fprintln(out, resp.StatusCode)
	return err
}
