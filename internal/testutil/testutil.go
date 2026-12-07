// Package testutil holds helpers shared by tests in several packages.
package testutil

import (
	"bytes"
	"compress/gzip"
	"testing"
	"time"
)

// WaitFor polls cond until it holds, failing t after 3 seconds.
func WaitFor(t testing.TB, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Gzip compresses s, as Logpush sends it.
func Gzip(s string) []byte {
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	_, _ = w.Write([]byte(s))
	_ = w.Close()
	return b.Bytes()
}
