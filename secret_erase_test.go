// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// BenchmarkKeepAliveDialledErasing measures what the accounts' engine
// running under erasing costs the app's HTTP connections it opens (a
// relay service's, kept alive for the next pass): the connection's own
// goroutines, started under runtime/secret, stay so for as long as it
// lives, and what they allocate is tracked and wiped as it's freed. Each
// request after the first goes over a connection dialled under erasing
// (Erasing) or not (Plain), made outside it, as the next pass's or a
// payment's would be. Built without GOEXPERIMENT=runtimesecret, both are
// the same.
//
// Measured on linux/amd64 (Go 1.27, GOEXPERIMENT=runtimesecret, Ryzen 7
// 7800X3D), 1 KiB answers over loopback: about 32 µs a request plain, 45
// µs over a connection dialled under erasing, the same 63 allocations
// (about 5 KB) either way. So about 13 µs a request, on the few requests
// a pass makes to relay services (a status, a quote and a submit for each
// relayed payment waiting), and on a payment's that reuses the
// connection: well under a millisecond every 15 s. That's why the engine
// runs under erasing whole (pqbackground.go, enginePass), its kept-alive
// connections included, rather than dialling outside it.
func BenchmarkKeepAliveDialledErasing(b *testing.B) {
	for _, mode := range []struct {
		name string
		dial func(func())
	}{{"Plain", func(f func()) { f() }}, {"Erasing", erasing}} {
		b.Run(mode.name, func(b *testing.B) {
			body := strings.Repeat("x", 1024)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, body)
			}))
			defer srv.Close()
			tr := &http.Transport{MaxIdleConnsPerHost: 1}
			defer tr.CloseIdleConnections()
			c := &http.Client{Transport: tr}
			get := func() {
				resp, err := c.Get(srv.URL)
				if err != nil {
					b.Fatal(err)
				}
				_, _ = io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
			}
			// The connection is dialled here, its goroutines started
			mode.dial(get)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				get()
			}
		})
	}
}
