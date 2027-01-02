package core

import (
	"sync/atomic"
	"testing"

	"douyin/internal/dy"
)

// TestDouyinRecommendOpensOnTwoPages: 推荐's first page is two of Douyin's, which
// overlap, and each one after it a single read (#2056).
func TestDouyinRecommendOpensOnTwoPages(t *testing.T) {
	var calls atomic.Int32
	pages := [][]dy.Video{{{ID: "a"}, {ID: "b"}}, {{ID: "b"}, {ID: "c"}}, {{ID: "d"}}}
	feed := dyWebFeed(func() ([]dy.Video, error) { return pages[calls.Add(1)-1], nil })
	if vs, err := feed(); err != nil || len(vs) != 3 || calls.Load() != 2 {
		t.Fatalf("first page: %v, %v after %d reads", vs, err, calls.Load())
	}
	if vs, err := feed(); err != nil || len(vs) != 1 || vs[0].ID != "d" {
		t.Fatalf("second page: %v, %v", vs, err)
	}
}
