// Copyright 2026 MyDouyin Authors
// SPDX-License-Identifier: Apache-2.0

package media

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// #2101: after a seek a netdisk file is read on in one request, as from its
// start. Each further one costs a netdisk's wait for the first byte.
func TestSeekReadsOnInOneRequest2101(t *testing.T) {
	payload := mkvPayload(13 << 20)
	const from = 1 << 20
	for _, mode := range []string{"cached", "uncached"} {
		t.Run(mode, func(t *testing.T) {
			if mode == "uncached" {
				t.Setenv("MYDOUYIN_NO_HEAD_CACHE", "1")
			}
			var seeks atomic.Int32
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if start, _, _, _ := parseSingleByteRange(r.Header.Get("Range"), int64(len(payload))); start >= from {
					seeks.Add(1)
				}
				http.ServeContent(w, r, "movie.mkv", time.Time{}, bytes.NewReader(payload))
			}))
			defer up.Close()
			u, release, err := ExposeCoreProxy(t.Context(), up.URL+"/movie.mkv", StreamOptions{}, true)
			if err != nil {
				t.Fatal(err)
			}
			defer release()
			seeks.Store(0)
			code, got, err := getRange(t, u, from, len(payload)-1)
			if err != nil || code != http.StatusPartialContent || !bytes.Equal(got, payload[from:]) {
				t.Fatalf("HTTP %d, %d bytes, err=%v", code, len(got), err)
			}
			if n := seeks.Load(); n != 1 {
				t.Fatalf("one seek took %d upstream requests", n)
			}
		})
	}
}
