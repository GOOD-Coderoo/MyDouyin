package media

import (
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

var (
	errLiveHLSTimeline = errors.New("直播字幕无法确认与播放画面的分段时间对应，请重新打开当前直播")
	errLiveHLSChanged  = errors.New("直播分段或时间基准已改变，请重新打开当前直播以对齐字幕")
	errLiveHLSFormat   = errors.New("当前直播封装不支持已校准的字幕时间轴")
	errLiveHLSHistory  = errors.New("直播字幕请求的分段已超出可确认的时间轴范围，请跳转到当前直播或重新打开字幕")
)

const liveHLSTimelineKeep = 120

// SubtitlePlaybackTimelineDiagnostics describes only the clock contract. It
// deliberately contains no source address, request headers, keys or transcript.
type SubtitlePlaybackTimelineDiagnostics struct {
	Mode         string `json:"mode"`
	Reason       string `json:"reason,omitempty"`
	SegmentCount int    `json:"segment_count,omitempty"`
	FirstSeq     *int64 `json:"first_seq,omitempty"`
}

// liveHLSTimeline is the coordinate system of a native Windows HLS player.
// Its origin comes only from the first media playlist actually served to that
// player, never from preflight or a subtitle reader's later live-edge poll.
// This is deliberately limited to one ordinary, unencrypted TS or fMP4 rendition
// and epoch. An fMP4 epoch must keep exactly the same initialization resource.
type liveHLSTimeline struct {
	mu       sync.Mutex
	ready    bool
	err      error
	firstSeq int64
	discSeq  string
	init     subtitleResource
	entries  map[int64]liveHLSTimelineEntry
	start    time.Duration
	end      time.Duration
	reason   string
	sabr     *sabrSubtitleClock // explicit muxed-TS producer contract; never an ordinary HLS exemption
}

type liveHLSTimelineEntry struct {
	segment  subtitleSegment
	resource subtitleResource
	start    time.Duration
	dur      time.Duration
}

type liveHLSTimelineState struct {
	Ready    bool
	Err      error
	FirstSeq int64
	Start    time.Duration
	End      time.Duration
}

type liveHLSReadHistory struct {
	start   time.Duration
	missing bool
}

func newLiveHLSTimeline() *liveHLSTimeline {
	return &liveHLSTimeline{entries: make(map[int64]liveHLSTimelineEntry)}
}

func (t *liveHLSTimeline) snapshot() liveHLSTimelineState {
	t.mu.Lock()
	defer t.mu.Unlock()
	err := t.err
	if t.sabr != nil && t.sabr.plan.subtitleClockFailure() != "" {
		err = errLiveHLSChanged
	}
	return liveHLSTimelineState{t.ready, err, t.firstSeq, t.start, t.end}
}

func (t *liveHLSTimeline) diagnostics() SubtitlePlaybackTimelineDiagnostics {
	t.mu.Lock()
	defer t.mu.Unlock()
	d := SubtitlePlaybackTimelineDiagnostics{Mode: "shared_pending", Reason: "native_origin_pending"}
	if t.ready {
		seq := t.firstSeq
		d = SubtitlePlaybackTimelineDiagnostics{Mode: "shared_ready", SegmentCount: len(t.entries), FirstSeq: &seq}
	}
	if t.err != nil || t.reason != "" {
		d.Mode, d.Reason = "rejected", t.reason
		if d.Reason == "" {
			d.Reason = "unproven_mapping"
		}
	}
	if t.sabr != nil {
		if reason := t.sabr.plan.subtitleClockFailure(); reason != "" {
			d.Mode, d.Reason = "rejected", reason
		}
	}
	return d
}

func (t *liveHLSTimeline) reject(err error, reason string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.err == nil {
		t.err, t.reason = err, reason
	}
}

// liveHLSEpoch refuses resets rather than inventing a new clock. In particular,
// a discontinuity inside either reader's window cannot be collapsed by EXTINF.
func liveHLSEpoch(text string, segments []subtitleSegment) (string, error) {
	epoch, _, err := liveHLSEpochDiagnostic(text, segments)
	return epoch, err
}

// liveHLSMap validates the metadata contract, not the initialization bytes.
// The ordinary subtitleFragmentAudio/native decoder paths validate those bytes
// outside this clock's lock. Requiring an explicit range offset avoids guessing
// an inherited MAP byte position that parseSubtitlePlaylist cannot represent.
func liveHLSMap(value string) (subtitleResource, bool) {
	var init subtitleResource
	var haveURI, haveRange bool
	for value != "" {
		name, rest, ok := strings.Cut(value, "=")
		if !ok || !strings.HasPrefix(rest, `"`) {
			return subtitleResource{}, false
		}
		field, rest, ok := strings.Cut(rest[1:], `"`)
		if !ok {
			return subtitleResource{}, false
		}
		if rest != "" {
			if !strings.HasPrefix(rest, ",") || len(rest) == 1 {
				return subtitleResource{}, false
			}
			rest = strings.TrimPrefix(rest, ",")
		}
		switch strings.TrimSpace(name) {
		case "URI":
			u, err := url.Parse(field)
			if haveURI || strings.TrimSpace(field) == "" || err != nil || u.Fragment != "" ||
				u.IsAbs() && (u.Scheme != "http" && u.Scheme != "https" || u.Hostname() == "") {
				return subtitleResource{}, false
			}
			init.url, haveURI = field, true
		case "BYTERANGE":
			if haveRange || !strings.Contains(field, "@") {
				return subtitleResource{}, false
			}
			br, _, err := subtitleByteRange(field, 0)
			if err != nil {
				return subtitleResource{}, false
			}
			init.byteRange, haveRange = br, true
		default:
			return subtitleResource{}, false
		}
		value = rest
	}
	return init, haveURI
}

// The existing proxy uses seg.ts as its fallback leaf for opaque source URLs.
// Inspect only that wrapper's encoded target to distinguish an explicit TS
// suffix from the fallback. This is not authentication: the complete signed
// wrapper remains the resource identity, and its usual route validates access.
func liveHLSMediaExt(rawURL string) string {
	ext := urlExt(rawURL, "")
	if ext != ".ts" {
		return ext
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != "http" || u.Hostname() != "127.0.0.1" || !strings.HasPrefix(u.Path, "/s/") {
		return ext
	}
	token, leaf, ok := strings.Cut(strings.TrimPrefix(u.Path, "/s/"), "/")
	if !ok || token == "" || leaf != "seg.ts" {
		return ext
	}
	query, err := url.ParseQuery(u.RawQuery)
	if err != nil || len(query) != 2 || len(query["u"]) != 1 || len(query["s"]) != 1 || query.Get("s") == "" {
		return ext
	}
	target, err := base64.RawURLEncoding.DecodeString(query.Get("u"))
	if err != nil {
		return ext
	}
	upstream, err := url.Parse(string(target))
	if err != nil || upstream.Hostname() == "" || upstream.Scheme != "http" && upstream.Scheme != "https" {
		return ext
	}
	return urlExt(upstream.String(), "")
}

func liveHLSEpochDiagnostic(text string, segments []subtitleSegment) (string, string, error) {
	epoch := "0"
	var manifestInit subtitleResource
	haveMap := false
	for line := range strings.SplitSeq(text, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case line == "#EXT-X-DISCONTINUITY":
			return "", "manifest_discontinuity", errLiveHLSChanged
		case line == "#EXT-X-MAP", strings.HasPrefix(line, "#EXT-X-MAP:"):
			init, ok := liveHLSMap(strings.TrimPrefix(line, "#EXT-X-MAP:"))
			if !ok {
				return "", "manifest_map", errLiveHLSFormat
			}
			if haveMap && init != manifestInit {
				return "", "init_identity", errLiveHLSChanged
			}
			manifestInit, haveMap = init, true
		case strings.HasPrefix(line, "#EXT-X-KEY:"):
			if subtitleAttributes(strings.TrimPrefix(line, "#EXT-X-KEY:"))["METHOD"] != "NONE" {
				return "", "encrypted", errLiveHLSFormat
			}
		case strings.HasPrefix(line, "#EXT-X-PART:"):
			return "", "manifest_part", errLiveHLSChanged
		case strings.HasPrefix(line, "#EXT-X-START:"):
			return "", "manifest_start", errLiveHLSChanged
		case strings.HasPrefix(line, "#EXT-X-SKIP:"):
			return "", "manifest_skip", errLiveHLSChanged
		case strings.HasPrefix(line, "#EXT-X-DISCONTINUITY-SEQUENCE:"):
			epoch = strings.TrimSpace(strings.TrimPrefix(line, "#EXT-X-DISCONTINUITY-SEQUENCE:"))
		}
	}
	if len(segments) > liveHLSTimelineKeep {
		return "", "manifest_limit", errLiveHLSFormat
	}
	for i, seg := range segments {
		switch {
		case seg.seq < 0:
			return "", "segment_sequence", errLiveHLSFormat
		case seg.dur <= 0:
			return "", "segment_duration", errLiveHLSFormat
		case seg.gap:
			return "", "manifest_gap", errLiveHLSFormat
		case seg.key != "":
			return "", "encrypted", errLiveHLSFormat
		}
		if haveMap {
			if seg.init.url == "" || i > 0 && seg.init != segments[0].init {
				return "", "segment_format", errLiveHLSFormat
			}
			// MAP is the fMP4 structural contract even for opaque/signed proxy
			// URLs. A known conflicting suffix is rejected, but bytes are not
			// fetched or sniffed here, and source tfdt never sets this origin.
			switch liveHLSMediaExt(seg.url) {
			case "", ".m4s", ".mp4":
			default:
				return "", "segment_format", errLiveHLSFormat
			}
		} else {
			if seg.init != (subtitleResource{}) {
				return "", "manifest_map", errLiveHLSFormat
			}
			if urlExt(seg.url, "") != ".ts" {
				return "", "ts_extension", errLiveHLSFormat
			}
		}
		if i > 0 && seg.seq != segments[i-1].seq+1 {
			return "", "segment_sequence", errLiveHLSTimeline
		}
	}
	return epoch, "", nil
}

// align maps a subtitle playlist onto the player's established epoch. A window
// must share an exact (sequence, signed URL, byte range, init, duration) entry;
// sequence numbers alone do not identify a rendition or a restarted stream.
func (t *liveHLSTimeline) align(segments []subtitleSegment, playlistText string) (bool, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.err != nil {
		return false, t.err
	}
	if !t.ready {
		return false, nil
	}
	return t.alignLocked(segments, playlistText)
}

func (t *liveHLSTimeline) alignLocked(segments []subtitleSegment, text string) (bool, error) {
	if len(segments) == 0 {
		t.reason = "empty_playlist"
		return false, errLiveHLSTimeline
	}
	epoch, reason, err := t.epoch(text, segments)
	if err != nil {
		t.reason = reason
		return false, err
	}
	if epoch != t.discSeq {
		t.reason = "epoch_changed"
		return false, errLiveHLSChanged
	}
	if t.sabr != nil && t.sabr.step > 0 {
		return t.alignSABRDVRLocked(segments)
	}
	if (segments[0].init.url == "") != (t.init.url == "") {
		t.reason = "segment_format"
		return false, errLiveHLSChanged
	}
	if segments[0].init != t.init {
		t.reason = "init_identity"
		return false, errLiveHLSChanged
	}
	var offset time.Duration
	found := false
	for _, seg := range segments {
		known, ok := t.entries[seg.seq]
		if !ok {
			continue
		}
		if known.resource != seg.subtitleResource || known.segment.init != seg.init || known.dur != seg.dur {
			t.reason = "segment_identity"
			return false, errLiveHLSTimeline
		}
		candidate := known.start - seg.start
		if found && candidate != offset {
			t.reason = "timeline_offset"
			return false, errLiveHLSTimeline
		}
		offset, found = candidate, true
	}
	if !found {
		t.reason = "no_overlap"
		return false, errLiveHLSTimeline
	}
	for i := range segments {
		segments[i].start += offset
	}
	t.rememberLocked(segments)
	t.reason = ""
	return true, nil
}

func (t *liveHLSTimeline) rememberLocked(segments []subtitleSegment) {
	last := segments[len(segments)-1]
	for _, seg := range segments {
		t.entries[seg.seq] = liveHLSTimelineEntry{segment: seg, resource: seg.subtitleResource, start: seg.start, dur: seg.dur}
	}
	// Retain a bounded overlap history. The immutable firstSeq still describes
	// the origin after old media has expired; absence is never permission to reset.
	latest := last.seq
	for seq := range t.entries {
		latest = max(latest, seq)
	}
	for seq := range t.entries {
		if seq < latest-liveHLSTimelineKeep+1 {
			delete(t.entries, seq)
		}
	}
	t.start, t.end = segments[0].start, last.start+last.dur
}

// segments includes retained playback metadata when the subtitle reader joins
// after its upstream window has slid. A URL may have expired upstream; the
// subsequent fetch must report that failure, not replace missing dialogue with
// the newer live edge. This retains no segment bytes or decoded audio.
func (t *liveHLSTimeline) segments(at time.Duration, fresh []subtitleSegment) []subtitleSegment {
	selected, _ := t.readSegments(at, fresh)
	return selected
}

func (t *liveHLSTimeline) readSegments(at time.Duration, fresh []subtitleSegment) ([]subtitleSegment, liveHLSReadHistory) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.ready || t.err != nil || len(fresh) == 0 {
		return nil, liveHLSReadHistory{}
	}
	if t.sabr != nil && t.sabr.step > 0 {
		return t.sabrSegmentsLocked(at, fresh), liveHLSReadHistory{}
	}
	for _, seg := range fresh {
		known, ok := t.entries[seg.seq]
		if !ok || known.segment != seg {
			return nil, liveHLSReadHistory{}
		}
	}
	last := fresh[len(fresh)-1]
	end := last.start + last.dur
	merged := make([]subtitleSegment, 0, len(t.entries))
	oldest := last
	for seq, entry := range t.entries {
		seg := entry.segment
		if seq < oldest.seq {
			oldest = seg
		}
		if seq <= last.seq && seg.start < end && seg.start+seg.dur > at {
			merged = append(merged, seg)
		}
	}
	slices.SortFunc(merged, func(a, b subtitleSegment) int {
		if a.start < b.start {
			return -1
		}
		if a.start > b.start {
			return 1
		}
		if a.seq < b.seq {
			return -1
		}
		if a.seq > b.seq {
			return 1
		}
		return 0
	})
	return merged, liveHLSReadHistory{start: oldest.start, missing: oldest.seq > t.firstSeq}
}

// checkReadHistory distinguishes unavailable metadata from a real audio gap.
// Check the selected metadata, not the current retention head: a native refresh
// may evict entries while the reader still owns a proven copy of them. fMP4 may
// initially look a negative offset before its first video boundary. Before
// padding, a positive spill offset accounts for the discarded predecessor's
// possible audio tail rather than treating unavailable history as real silence.
// An expired read rejects that request, not the immutable playback epoch. A
// subsequent seek within retained history can still use the original anchor.
func (t *liveHLSTimeline) checkReadHistory(at time.Duration, history liveHLSReadHistory, offset time.Duration) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.err != nil {
		return t.err
	}
	if !t.ready || !history.missing {
		return nil // pending, unpublished edge, or computable SABR DVR resources
	}
	if at < history.start+offset {
		t.reason = "history_expired"
		return errLiveHLSHistory
	}
	return nil
}

func (t *liveHLSTimeline) observe(text, baseURL string) {
	segments, child, err := parseSubtitlePlaylist(baseURL, text)
	if child != "" {
		return // master responses do not choose a playback origin
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.err != nil {
		return
	}
	if err != nil || len(segments) == 0 {
		t.err = errLiveHLSTimeline
		t.reason = "empty_playlist"
		if err != nil {
			t.reason = "playlist_parse"
		}
		return
	}
	epoch, reason, err := t.epoch(text, segments)
	if err != nil {
		t.err, t.reason = err, reason
		return
	}
	if !t.ready {
		t.firstSeq, t.discSeq, t.ready = segments[0].seq, epoch, true
		t.init = segments[0].init
		if t.sabr != nil && t.sabr.step > 0 {
			if _, err := t.alignSABRDVRLocked(segments); err != nil {
				t.err = err
			}
			return
		}
		t.rememberLocked(segments)
		return
	}
	if _, err := t.alignLocked(segments, text); err != nil {
		t.err = err
	}
}

// prepareSubtitleTimeline is called before native video.OpenURL. VOD, split,
// transformed and remuxed streams have different clock contracts and stay nil.
func (r *proxyRoute) prepareSubtitleTimeline(source string, vod bool) *liveHLSTimeline {
	t, _ := r.prepareSubtitleTimelineWithDiagnostics(source, vod)
	return t
}

func (r *proxyRoute) prepareSubtitleTimelineWithDiagnostics(source string, vod bool) (*liveHLSTimeline, SubtitlePlaybackTimelineDiagnostics) {
	d := SubtitlePlaybackTimelineDiagnostics{Mode: "legacy"}
	switch {
	case r == nil:
		d.Reason = "no_route"
	case vod:
		d.Reason = "vod"
	case !isPlaylistResponse(source, ""):
		d.Reason = "not_hls"
	case r.playlist != nil:
		d.Reason = "custom_playlist"
	case r.flv != nil:
		d.Reason = "flv"
	case r.dash != nil:
		d.Reason = "dash"
	case r.sabr != nil && r.sabr.subtitleClockReason() != "":
		d.Reason = r.sabr.subtitleClockReason()
	case r.mkvPlan != nil:
		d.Reason = "mkv"
	case r.mp4 != nil:
		d.Reason = "mp4_split"
	case r.split != nil:
		d.Reason = "hls_split"
	case r.plan != nil:
		d.Reason = "cenc"
	case r.responseTransform != nil:
		d.Reason = "response_transform"
	case r.filterAds:
		d.Reason = "ad_filter"
	case r.passthrough:
		d.Reason = "passthrough"
	case r.hasEncryption.Load():
		d.Reason = "encrypted"
	}
	if d.Reason != "" {
		return nil, d
	}
	r.mu.Lock()
	remux := r.hevcRemux != nil
	cached := string(r.cachedBody)
	r.mu.Unlock()
	if remux {
		d.Reason = "remux"
		return nil, d
	}
	// Preflight can establish capability, never the time origin. A known
	// encrypted/resetting/invalid media response stays on the legacy contract.
	segments, child, err := parseSubtitlePlaylist(source, cached)
	if err != nil {
		d.Reason = "playlist_parse"
		return nil, d
	}
	if child == "" {
		if len(segments) > 0 {
			d.SegmentCount = len(segments)
			seq := segments[0].seq
			d.FirstSeq = &seq
		}
		if _, reason, err := liveHLSEpochDiagnostic(cached, segments); err != nil {
			d.Reason = reason
			return nil, d
		}
	}
	t := newLiveHLSTimeline()
	if r.sabr != nil {
		t.sabr = &sabrSubtitleClock{plan: r.sabr, source: source, step: r.sabr.src.DVR}
		r.sabr.subtitleClockOn.Store(true)
	}
	if !r.subtitleTimeline.CompareAndSwap(nil, t) {
		t = r.subtitleTimeline.Load()
	}
	return t, t.diagnostics()
}

func (r *proxyRoute) observeNativeSubtitleTimeline(request *http.Request, text string) {
	t := r.subtitleTimeline.Load()
	if t == nil || request.Method != http.MethodGet || request.Header.Get(subtitleAudioHeader) != "" || !strings.HasPrefix(strings.TrimSpace(text), "#EXTM3U") {
		return
	}
	r.mu.Lock()
	remux := r.hevcRemux != nil
	r.mu.Unlock()
	if remux {
		t.reject(errLiveHLSFormat, "remux")
		return
	}
	base := &url.URL{Scheme: "http", Host: request.Host, Path: request.URL.Path, RawQuery: request.URL.RawQuery}
	t.observe(text, base.String())
}
