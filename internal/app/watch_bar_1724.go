package app

import (
	"douyin/internal/dy"
	"douyin/internal/hg"
	"douyin/internal/hub"
	"douyin/internal/yt"
	"github.com/egoist/mygo/ui"
)

// watchBar is how far a video was watched, along the foot of its cover: frac
// of the width in color, over a faint track. A cover not watched has none.
func watchBar(c *ui.Context, frac float32, color ui.Color) {
	if frac <= 0 {
		return
	}
	ui.Box(c.Key("watch-bar")).Absolute().Left(0).Right(0).Bottom(0).Height(3).Background(ui.RGBA(255, 255, 255, 0.3)).PassThrough().Children(func() {
		ui.Box(c).Absolute().Left(0).Top(0).Bottom(0).WidthPercent(100 * min(1, frac)).Background(color).PassThrough()
	})
}

// watchedFrac is how much of it a record of the timeline says was watched: of
// the whole work when total says how many episodes it has, else of the episode
// last played. One whose place or length is not known, as 抖音's, was watched
// all the same, and counts as through.
func watchedFrac(it hub.Item, total int) float32 {
	if it.Live {
		return 0
	}
	part := float32(1)
	if it.Unfinished() && it.Duration > 0 {
		part = float32(it.Progress) / float32(it.Duration)
	}
	if total > 1 && it.Episode > 0 {
		return (float32(min(it.Episode, total)-1) + part) / float32(total)
	}
	return part
}

// watchedOn is watchedFrac of what the timeline has for id, 0 for nothing.
// 无痕模式 hides the records of its sources here as in 观看记录.
func (a *app) watchedOn(src hub.Source, id string, total int) float32 {
	if a.incognitoFor(src) {
		return 0
	}
	it, ok := a.hub.Get(src, id)
	if !ok {
		return 0
	}
	return watchedFrac(it, total)
}

// dyWatched is watchedOn for a short video in p. 观看历史 has nothing but
// watched videos, so there only a known place is worth a bar.
func (a *app) dyWatched(p *page, v dy.Video) float32 {
	if v.Live != nil {
		return 0
	}
	if p.isWatchHistory() {
		if it, _ := a.hub.Get(a.shortVideoSource(), v.ID); it.Progress <= 0 {
			return 0
		}
	}
	return a.watchedOn(a.shortVideoSource(), v.ID, 0)
}

// ytWatched is how far v was watched here, else on the account.
func (a *app) ytWatched(v yt.Video) float32 {
	if v.IsLive || v.PlaylistID != "" || a.incognitoFor(hub.YouTube) {
		return 0
	}
	if frac := a.watchedOn(hub.YouTube, v.ID, 0); frac > 0 {
		return frac
	}
	return float32(v.WatchedPercent) / 100
}

// hgWatchedFrac is how much of a drama was watched, by its episodes: they are
// a minute or two each. total is how many the card says it has.
func hgWatchedFrac(e hg.WatchEntry, total int) float32 {
	switch {
	case e.EpisodeIndex <= 0:
		return 0
	case e.SeriesDone():
		return 1
	}
	return watchedFrac(hub.Item{Episode: e.EpisodeIndex, Progress: e.Position, Duration: e.Duration}, max(total, e.EpisodeCount))
}
