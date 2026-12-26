//go:build linux && !android && !mydouyin_web

package media

import (
	"sync"
	"time"
)

type linuxCloseGroup struct {
	jobs sync.WaitGroup
}

var linuxPlayback linuxCloseGroup

func (g *linuxCloseGroup) closeAsync(fn func()) {
	if fn == nil {
		return
	}
	g.jobs.Go(fn)
}

func closeLinuxPlayerAsync(vp interface{ Close() }) {
	if vp == nil {
		return
	}
	linuxPlayback.closeAsync(func() {
		vp.Close()
	})
}

// ShutdownPlayback waits for any in-flight asynchronous GStreamer player
// teardown goroutines to finish before process exit.
func ShutdownPlayback(timeout time.Duration) bool {
	done := make(chan struct{})
	go func() {
		linuxPlayback.jobs.Wait()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-time.After(timeout):
		return false
	}
}
