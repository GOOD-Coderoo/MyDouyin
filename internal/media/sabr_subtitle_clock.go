package media

import (
	"fmt"
	"math"
	"runtime"
	"strings"
	"time"
)

// sabrSubtitleClock is deliberately not a second rendition's clock. Windows'
// live SABR TS bridge serves video and AAC together as stream.m3u8/seg_N.ts;
// subtitles read those identical resources. Non-TS and VOD plans keep their
// existing independent-audio contract.
//
// DVR lists may contain thousands of entries. This producer promises a fixed
// segment step and consecutive canonical resources. Only under that explicit
// contract can a bounded clock compute an old published entry without keeping
// its entire manifest. The first native manifest's *first* sequence remains
// time zero, even when the native player initially presents a near-head entry
// at a large Position. A GET or source PTS never identifies a presented frame.
type sabrSubtitleClock struct {
	plan   *sabrPlan
	source string
	step   time.Duration // DVR only; zero retains ordinary overlap validation
}

func (p *sabrPlan) subtitleClockReason() string {
	switch {
	case !p.src.Live:
		return "sabr" // preserve the existing VOD/unspecified-plan gate
	case runtime.GOOS != "windows":
		return "sabr_platform"
	case !p.useTS || p.muxed:
		return "sabr_non_ts"
	case p.video == nil || p.video.meta == nil || len(p.video.initData) == 0:
		return "sabr_video_init"
	case p.video.meta.Codec != "avc" && p.video.meta.Codec != "hevc":
		return "sabr_video_codec"
	case p.audio == nil:
		return "sabr_no_audio"
	case p.audio.meta == nil || len(p.audio.initData) == 0:
		return "sabr_audio_init"
	case p.audio.meta.Codec != "aac" || !strings.HasPrefix(strings.ToLower(p.audio.track.Codecs), "mp4a."):
		return "sabr_audio_codec"
	case p.src.DVR < 0 || p.src.DVR > 0 && (p.src.DVR < time.Second || p.src.DVR > 180*time.Second || p.src.DVR%time.Millisecond != 0):
		return "sabr_dvr_step"
	case p.subtitleInitChanged.Load():
		return "sabr_track_reset"
	case p.subtitlePTSChanged.Load():
		return "sabr_pts_reset"
	}
	video := strings.ToLower(p.video.track.Codecs)
	if !(p.video.meta.Codec == "avc" && strings.HasPrefix(video, "avc1.") ||
		p.video.meta.Codec == "hevc" && (strings.HasPrefix(video, "hvc1.") || strings.HasPrefix(video, "hev1."))) {
		return "sabr_video_codec"
	}
	return ""
}

func (s *sabrSubtitleClock) resource(seq int64) subtitleResource {
	return subtitleResource{url: s.source[:strings.LastIndexByte(s.source, '/')+1] + fmt.Sprintf("seg_%d.ts", seq)}
}

func (p *sabrPlan) subtitleClockFailure() string {
	if p.subtitleInitChanged.Load() {
		return "sabr_track_reset"
	}
	if p.subtitlePTSChanged.Load() {
		return "sabr_pts_reset"
	}
	return ""
}

// observeSubtitleVideoPTS detects an unannounced source-timestamp reset. The
// reference is a validation phase, not native time zero: it neither rebases the
// muxed TS bytes nor chooses which prefetched frame the player presents. The
// one-second allowance rejects large resets only, not a claim of millisecond
// precision. Header rounding, a frame-boundary variation, and out-of-order
// prefetch/rewind must not be mistaken for a discontinuity.
//
// These are the original fMP4 sample times before MPEG-TS's 33-bit output wrap.
// A continuous fMP4 timeline crossing that TS wrap keeps the same phase. An
// unexplained reset of the fMP4 source itself is not silently unwrapped.
func (p *sabrPlan) observeSubtitleVideoPTS(seq int, samples []fMP4Sample) {
	if !p.subtitleClockOn.Load() || p.subtitleClockFailure() != "" {
		return
	}
	if seq < 1 || len(samples) == 0 || p.video.meta.Timescale == 0 {
		p.subtitlePTSChanged.Store(true)
		return
	}
	p.video.mu.Lock()
	header, timed := p.video.segTime[seq]
	p.video.mu.Unlock()
	if !timed || header[0] < 0 || header[0] > math.MaxInt64/int64(time.Millisecond) {
		p.subtitlePTSChanged.Store(true)
		return
	}
	reference := time.Duration(header[0]) * time.Millisecond
	if p.src.DVR > 0 {
		if int64(seq) > math.MaxInt64/int64(p.src.DVR) {
			p.subtitlePTSChanged.Store(true)
			return
		}
		reference = time.Duration(seq) * p.src.DVR
	}
	seconds := trackTimeSeconds(samples[0].PTS, p.video.meta)
	if math.IsNaN(seconds) || math.IsInf(seconds, 0) || seconds < -1 || seconds >= float64(math.MaxInt64)/float64(time.Second) {
		p.subtitlePTSChanged.Store(true)
		return
	}
	at := time.Duration(math.Round(seconds * float64(time.Second)))
	if at < time.Duration(math.MinInt64)+reference {
		p.subtitlePTSChanged.Store(true)
		return
	}
	phase := at - reference
	p.progMu.Lock()
	if !p.subtitleVideoPhaseKnown {
		p.subtitleVideoPhase, p.subtitleVideoPhaseKnown = phase, true
	} else if math.Abs(float64(phase)-float64(p.subtitleVideoPhase)) > float64(time.Second) {
		p.subtitlePTSChanged.Store(true)
	}
	p.progMu.Unlock()
}

func (t *liveHLSTimeline) epoch(text string, segments []subtitleSegment) (string, string, error) {
	if t.sabr == nil {
		return liveHLSEpochDiagnostic(text, segments)
	}
	s := t.sabr
	if reason := s.plan.subtitleClockFailure(); reason != "" {
		return "", reason, errLiveHLSChanged
	}
	checked := segments
	if s.step > 0 {
		// Scan every tag with the ordinary strict epoch rules. The segment
		// count exception belongs only to this fixed-step producer, not to
		// liveHLSEpochDiagnostic or an arbitrary remote playlist.
		checked = segments[:min(len(segments), liveHLSTimelineKeep)]
		if len(segments) > int(12*time.Hour/s.step)+1 {
			return "", "sabr_dvr_span", errLiveHLSFormat
		}
	}
	epoch, reason, err := liveHLSEpochDiagnostic(text, checked)
	if err != nil {
		return "", reason, err
	}
	if strings.Contains(text, "#EXT-X-ENDLIST") || epoch != "0" {
		return "", "sabr_epoch", errLiveHLSChanged
	}
	for i, seg := range segments {
		if seg.seq < 1 || i > 0 && seg.seq != segments[i-1].seq+1 || seg.subtitleResource != s.resource(seg.seq) ||
			seg.init != (subtitleResource{}) || seg.key != "" || seg.iv != "" || seg.gap {
			return "", "sabr_segment_identity", errLiveHLSTimeline
		}
		if s.step > 0 && seg.dur != s.step {
			return "", "sabr_segment_duration", errLiveHLSChanged
		}
	}
	return epoch, "", nil
}

func (t *liveHLSTimeline) alignSABRDVRLocked(segments []subtitleSegment) (bool, error) {
	step := t.sabr.step
	for i := range segments {
		delta := segments[i].seq - t.firstSeq
		if delta < 0 || delta > math.MaxInt64/int64(step)-1 {
			t.reason = "sabr_sequence_reset"
			return false, errLiveHLSChanged
		}
		segments[i].start = time.Duration(delta) * step
	}
	// Keep no more metadata than the ordinary clock. Earlier DVR identities
	// remain computable from the immutable producer contract, not from a
	// later reader's live-edge poll, and no encoded media is retained here.
	clear(t.entries)
	for _, seg := range segments[max(0, len(segments)-liveHLSTimelineKeep):] {
		t.entries[seg.seq] = liveHLSTimelineEntry{segment: seg, resource: seg.subtitleResource, start: seg.start, dur: seg.dur}
	}
	last := segments[len(segments)-1]
	t.start, t.end, t.reason = segments[0].start, last.start+last.dur, ""
	return true, nil
}

func (t *liveHLSTimeline) sabrSegmentsLocked(at time.Duration, fresh []subtitleSegment) []subtitleSegment {
	s := t.sabr
	if reason := s.plan.subtitleClockFailure(); reason != "" {
		t.err, t.reason = errLiveHLSChanged, reason
		return nil
	}
	last := fresh[len(fresh)-1].seq
	for _, seg := range fresh {
		if seg.seq < t.firstSeq || seg.seq-t.firstSeq > math.MaxInt64/int64(s.step)-1 ||
			seg.start != time.Duration(seg.seq-t.firstSeq)*s.step || seg.dur != s.step || seg.subtitleResource != s.resource(seg.seq) {
			t.err, t.reason = errLiveHLSTimeline, "sabr_segment_identity"
			return nil
		}
	}
	delta := max(time.Duration(0), at) / s.step
	if int64(delta) > math.MaxInt64-t.firstSeq {
		return nil
	}
	first := t.firstSeq + int64(delta)
	if first > last {
		return nil // unpublished live edge: wait, do not invent silence
	}
	count := min(last-first+1, int64(liveHLSTimelineKeep))
	selected := make([]subtitleSegment, 0, count)
	for seq := first; seq < first+count; seq++ {
		selected = append(selected, subtitleSegment{subtitleResource: s.resource(seq), seq: seq, start: time.Duration(seq-t.firstSeq) * s.step, dur: s.step})
	}
	return selected
}
