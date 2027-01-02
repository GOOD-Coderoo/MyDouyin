package media

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"path"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

const subtitleAudioHeader = "X-MyDouyin-Subtitle-Audio"

// fMP4 access units need not end at the video/EXTINF boundary. Keep their real
// PCM interval, but never let a malformed track allocate an unbounded segment
// or make an arbitrarily old fragment relevant to a new read.
const subtitleFMP4MaxLead = time.Second
const subtitleFMP4MaxSpill = time.Second

var errSubtitleFMP4Span = errors.New("HLS 音频分段时间或音画偏移超出支持范围")

type subtitleHLS struct {
	root, media      string
	live             bool
	vod              []subtitleSegment
	cache            map[string][]byte
	timeline         map[int64]time.Duration
	playbackTimeline *liveHLSTimeline
	clockFallback    atomic.Pointer[SubtitlePlaybackTimelineDiagnostics]
	readHistory      liveHLSReadHistory
	last             subtitleSegment
	decoded          SubtitlePCM
}

type subtitleResource struct{ url, byteRange string }

type subtitleSegment struct {
	subtitleResource
	init       subtitleResource
	key, iv    string
	seq        int64
	start, dur time.Duration
	gap        bool
}

// Only the explicit SABR muxed-TS producer shares this audio-span contract.
// Ordinary TS and legacy transformed live inputs retain their EXTINF behavior.
// The adapter identity is immutable after preparation; no URL suffix is proof.
func (h *subtitleHLS) sharedSABRTS() bool {
	return h.playbackTimed() && h.playbackTimeline.sabr != nil
}

// The native clock is immutable evidence, not a clock we can rebase when a
// stream changes. A reader that loses that evidence can still use the existing
// uncalibrated live reader, but must tell its session that cue times changed
// contract. Only the read owner changes the fallback; session probes are atomic.
func (h *subtitleHLS) playbackTimed() bool {
	return h.live && h.playbackTimeline != nil && h.clockFallback.Load() == nil
}

func (h *subtitleHLS) playbackDiagnostics() SubtitlePlaybackTimelineDiagnostics {
	if d := h.clockFallback.Load(); d != nil {
		return *d
	}
	return h.playbackTimeline.diagnostics()
}

func (h *subtitleHLS) fallbackPlaybackClock(err error) bool {
	if !h.playbackTimed() ||
		!(errors.Is(err, errLiveHLSTimeline) || errors.Is(err, errLiveHLSChanged) || errors.Is(err, errLiveHLSFormat) || errors.Is(err, errLiveHLSHistory)) {
		return false
	}
	d := h.playbackTimeline.diagnostics()
	d.Mode, d.FirstSeq = "legacy", nil
	if d.Reason == "" {
		d.Reason = "timeline_unproven"
	}
	// Cached initialization bytes or an overlapping sequence from the old epoch
	// cannot establish the new stream's identity, even if its path is unchanged.
	clear(h.cache)
	clear(h.timeline)
	h.last, h.decoded, h.readHistory = subtitleSegment{}, SubtitlePCM{}, liveHLSReadHistory{}
	h.vod = nil
	if h.playbackTimeline.sabr != nil {
		// Without the shared clock, live SABR reads its own audio playlist again.
		h.media = h.root[:strings.LastIndexByte(h.root, '/')+1] + "audio.m3u8"
	}
	h.clockFallback.Store(&d)
	return true
}

func (h *subtitleHLS) playbackPCMError() error {
	if h.playbackTimed() {
		return h.playbackTimeline.snapshot().Err
	}
	return nil
}

func (h *subtitleHLS) read(ctx context.Context, at, length time.Duration) (SubtitlePCM, error) {
	out, err := h.readOnce(ctx, at, length)
	if h.fallbackPlaybackClock(err) {
		// One bounded reread drops all PCM assembled under the lost shared
		// mapping. Fetch/parse/decode/network failures still leave through the
		// normal error path; they never become an unbounded retry loop.
		if err := ctx.Err(); err != nil {
			return SubtitlePCM{}, err
		}
		return h.readOnce(ctx, at, length)
	}
	return out, err
}

func (h *subtitleHLS) readOnce(ctx context.Context, at, length time.Duration) (out SubtitlePCM, err error) {
	// Native playlist refreshes can reject any shared clock during a fetch,
	// decode, cached read or cancellation. No return path may publish PCM from
	// that rejected epoch, including samples collected earlier in this call.
	defer func() {
		if clockErr := h.playbackPCMError(); clockErr != nil {
			h.last, h.decoded = subtitleSegment{}, SubtitlePCM{}
			out, err = SubtitlePCM{}, clockErr
		} else if h.playbackTimed() && (errors.Is(err, errLiveHLSTimeline) || errors.Is(err, errLiveHLSChanged) || errors.Is(err, errLiveHLSFormat) || errors.Is(err, errLiveHLSHistory)) {
			out = SubtitlePCM{}
		}
	}()
	out = newSubtitlePCM(at, length)
	for len(out.Samples) < cap(out.Samples) {
		segments, complete, err := h.playlist(ctx, out.End)
		if err != nil {
			if clockErr := h.playbackPCMError(); clockErr != nil {
				return SubtitlePCM{}, clockErr
			}
			return out, err
		}
		for _, seg := range segments {
			// Legacy live sources may be transformed (for example FLV to
			// short MAP fragments) without a proven native playback clock.
			// Keep their existing EXTINF read contract at an unpublished edge.
			if seg.init.url != "" && (!h.live || h.playbackTimed()) || h.sharedSABRTS() {
				if seg.start+seg.dur+subtitleFMP4MaxSpill <= out.End || len(out.Samples) == cap(out.Samples) {
					continue
				}
				if seg.gap {
					out.pad(min(max(0, int((seg.start+seg.dur-out.End).Round(pcmTick)/pcmTick)), cap(out.Samples)-len(out.Samples)))
					continue
				}
				if seg != h.last {
					pcm, err := h.decode(ctx, seg)
					if err != nil {
						if clockErr := h.playbackPCMError(); clockErr != nil {
							return SubtitlePCM{}, clockErr
						}
						return out, err
					}
					h.last, h.decoded = seg, pcm
				}
				// Do not pad to video start/end: the preceding audio may spill
				// past that cut, and this fragment may start before it. appendAt
				// only inserts silence for an actual gap between audio intervals.
				if h.decoded.End > out.End {
					if h.decoded.Start > out.End && h.playbackTimed() {
						if err := h.playbackTimeline.checkReadHistory(out.End, h.readHistory, subtitleFMP4MaxSpill); err != nil {
							return SubtitlePCM{}, err
						}
					}
					out.appendAt(h.decoded.Start, h.decoded.Samples)
				}
				continue
			}
			if seg.start+seg.dur <= out.End || len(out.Samples) == cap(out.Samples) {
				continue
			}
			if seg.start > out.End {
				out.pad(min(int((seg.start-out.End).Round(pcmTick)/pcmTick), cap(out.Samples)-len(out.Samples)))
				if len(out.Samples) == cap(out.Samples) {
					break
				}
			}
			if seg != h.last && !seg.gap {
				pcm, err := h.decode(ctx, seg)
				if err != nil {
					return out, err
				}
				h.last, h.decoded = seg, pcm
			}
			if !seg.gap {
				out.appendAt(h.decoded.Start, h.decoded.Samples)
			}
			out.pad(min(max(0, int((seg.start+seg.dur-out.End).Round(pcmTick)/pcmTick)), cap(out.Samples)-len(out.Samples)))
		}
		// A native epoch change may arrive after the playlist was aligned.
		if err := h.playbackPCMError(); err != nil {
			return SubtitlePCM{}, err
		}
		if len(out.Samples) == cap(out.Samples) {
			return out, nil
		}
		if complete {
			// Only a completed playlist proves there can be no later fragment
			// covering a short audio tail before the final video boundary.
			if len(segments) > 0 {
				last := segments[len(segments)-1]
				if last.init.url != "" {
					out.pad(min(max(0, int((last.start+last.dur-out.End).Round(pcmTick)/pcmTick)), cap(out.Samples)-len(out.Samples)))
				}
			}
			if len(out.Samples) == cap(out.Samples) {
				return out, nil
			}
			return out, io.EOF
		}
		select {
		case <-ctx.Done():
			return out, ctx.Err()
		case <-time.After(300 * time.Millisecond):
		}
	}
	return out, nil
}

func (h *subtitleHLS) playlist(ctx context.Context, at time.Duration) ([]subtitleSegment, bool, error) {
	h.readHistory = liveHLSReadHistory{}
	if h.vod != nil {
		return h.vod, true, nil
	}
	rawURL := h.media
	if rawURL == "" {
		rawURL = h.root
	}
	for range 4 {
		body, err := h.fetch(ctx, subtitleResource{url: rawURL}, maxPlaylistBytes)
		if err != nil {
			return nil, false, err
		}
		text := string(body)
		if !strings.HasPrefix(strings.TrimSpace(text), "#EXTM3U") {
			return nil, false, errors.New("无法读取 HLS 音频播放列表")
		}
		segments, child, err := parseSubtitlePlaylist(rawURL, text)
		if err != nil {
			return nil, false, err
		}
		if child != "" {
			rawURL = child
			continue
		}
		h.media = rawURL
		complete := strings.Contains(text, "#EXT-X-ENDLIST")
		if h.live && len(segments) > 0 {
			if h.playbackTimed() {
				ready, err := h.playbackTimeline.align(segments, text)
				if err != nil {
					return nil, false, err
				}
				if !ready {
					return nil, false, nil
				}
				queryAt := at
				if segments[0].init.url != "" || h.sharedSABRTS() {
					// Decode bounded preroll again on every seek/reread rather
					// than depending on the previous call's single PCM cache.
					queryAt -= subtitleFMP4MaxSpill
				}
				segments, h.readHistory = h.playbackTimeline.readSegments(queryAt, segments)
				var historyOffset time.Duration
				if len(segments) > 0 && (segments[0].init.url != "" || h.sharedSABRTS()) {
					historyOffset = -subtitleFMP4MaxLead
				}
				if err := h.playbackTimeline.checkReadHistory(at, h.readHistory, historyOffset); err != nil {
					return nil, false, err
				}
			} else {
				h.alignLive(segments, at)
			}
		} else if complete {
			h.vod = segments
		}
		return segments, complete, nil
	}
	return nil, false, errors.New("HLS 音频播放列表嵌套过深")
}

func (h *subtitleHLS) alignLive(segments []subtitleSegment, at time.Duration) {
	// For the first poll, anchor near the live edge. On subsequent polls use
	// the overlapping sequence number so sliding playlists never reset time.
	first := max(0, len(segments)-3)
	offset := at - segments[first].start
	if h.timeline == nil {
		h.timeline = make(map[int64]time.Duration)
	}
	for _, seg := range segments {
		if previous, ok := h.timeline[seg.seq]; ok {
			offset = previous - seg.start
			first = 0
			break
		}
	}
	clear(h.timeline)
	for i := range segments {
		segments[i].start += offset
		if i < first {
			segments[i].gap = true
		}
		h.timeline[segments[i].seq] = segments[i].start
	}
}

func parseSubtitlePlaylist(rawURL, text string) ([]subtitleSegment, string, error) {
	base, err := url.Parse(rawURL)
	if err != nil {
		return nil, "", err
	}
	resolve := func(ref string) string {
		if ref == "" {
			return ""
		}
		u, err := base.Parse(ref)
		if err != nil {
			return ""
		}
		return u.String()
	}
	var seq, byteEnd int64
	var start, duration time.Duration
	var init subtitleResource
	var segmentRange, previousURL, key, iv, firstVariant, group string
	var gap, variant bool
	audioByGroup := make(map[string]string)
	var segments []subtitleSegment
	for line := range strings.SplitSeq(text, "\n") {
		line = strings.TrimSpace(line)
		name, value, _ := strings.Cut(line, ":")
		switch name {
		case "#EXT-X-MEDIA-SEQUENCE":
			seq, _ = strconv.ParseInt(value, 10, 64)
		case "#EXT-X-MEDIA":
			attrs := subtitleAttributes(value)
			g := attrs["GROUP-ID"]
			if attrs["TYPE"] == "AUDIO" && attrs["URI"] != "" && (audioByGroup[g] == "" || attrs["DEFAULT"] == "YES") {
				audioByGroup[g] = resolve(attrs["URI"])
			}
		case "#EXT-X-STREAM-INF":
			variant = true
			if firstVariant == "" {
				group = subtitleAttributes(value)["AUDIO"]
			}
		case "#EXTINF":
			n, _, _ := strings.Cut(value, ",")
			seconds, err := strconv.ParseFloat(n, 64)
			if err != nil || math.IsNaN(seconds) || seconds <= 0 || seconds > 180 {
				return nil, "", errors.New("HLS 音频分段时长无效")
			}
			duration = time.Duration(math.Round(seconds * float64(time.Second)))
		case "#EXT-X-MAP":
			attrs := subtitleAttributes(value)
			br, _, err := subtitleByteRange(attrs["BYTERANGE"], 0)
			if err != nil {
				return nil, "", err
			}
			init = subtitleResource{resolve(attrs["URI"]), br}
		case "#EXT-X-BYTERANGE":
			segmentRange = value
		case "#EXT-X-GAP":
			gap = true
		case "#EXT-X-KEY":
			attrs := subtitleAttributes(value)
			switch attrs["METHOD"] {
			case "NONE":
				key, iv = "", ""
			case "AES-128":
				key, iv = resolve(attrs["URI"]), attrs["IV"]
				if key == "" {
					return nil, "", errors.New("HLS AES-128 密钥地址无效")
				}
			default:
				return nil, "", errors.New("AI 字幕暂不支持此 HLS 音轨的加密方式")
			}
		default:
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			uri := resolve(line)
			if variant {
				if firstVariant == "" {
					firstVariant = uri
				}
				variant = false
				continue
			}
			if duration == 0 || uri == "" {
				continue
			}
			if uri != previousURL {
				byteEnd = 0
			}
			br, end, err := subtitleByteRange(segmentRange, byteEnd)
			if err != nil {
				return nil, "", err
			}
			segments = append(segments, subtitleSegment{subtitleResource{uri, br}, init, key, iv, seq, start, duration, gap})
			start, seq = start+duration, seq+1
			previousURL, byteEnd, duration, segmentRange, gap = uri, end, 0, "", false
		}
	}
	if audio := audioByGroup[group]; audio != "" {
		firstVariant = audio
	}
	return segments, firstVariant, nil
}

func subtitleAttributes(value string) map[string]string {
	out := make(map[string]string)
	for value != "" {
		key, rest, ok := strings.Cut(value, "=")
		if !ok {
			break
		}
		var field string
		if strings.HasPrefix(rest, `"`) {
			field, rest, _ = strings.Cut(rest[1:], `"`)
			rest = strings.TrimPrefix(rest, ",")
		} else {
			field, rest, _ = strings.Cut(rest, ",")
		}
		out[strings.TrimSpace(key)] = field
		value = rest
	}
	return out
}

func subtitleByteRange(value string, offset int64) (string, int64, error) {
	if value == "" {
		return "", 0, nil
	}
	n, from, explicit := strings.Cut(value, "@")
	size, sizeErr := strconv.ParseInt(n, 10, 64)
	var offsetErr error
	if explicit {
		offset, offsetErr = strconv.ParseInt(from, 10, 64)
	}
	if sizeErr != nil || offsetErr != nil || size <= 0 || offset < 0 || offset > math.MaxInt64-size {
		return "", 0, errors.New("HLS 音频分段字节范围无效")
	}
	return fmt.Sprintf("bytes=%d-%d", offset, offset+size-1), offset + size, nil
}

func (h *subtitleHLS) fetch(ctx context.Context, resource subtitleResource, limit int64) ([]byte, error) {
	root, _ := url.Parse(h.root)
	u, err := url.Parse(resource.url)
	if err != nil || u.Scheme != root.Scheme || u.Host != root.Host || !strings.HasPrefix(u.Path, root.Path[:strings.LastIndexByte(root.Path, '/')+1]) {
		return nil, errors.New("HLS 音频地址未通过播放器代理")
	}
	ctx, cancel := context.WithTimeout(ctx, 24*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, resource.url, nil)
	if err != nil {
		return nil, errors.New("HLS 音频地址无效")
	}
	if resource.byteRange != "" {
		req.Header.Set("Range", resource.byteRange)
	}
	req.Header.Set(subtitleAudioHeader, "1")
	resp, err := subtitleProxyClient.Do(req)
	if err != nil {
		return nil, errors.New("无法读取 HLS 音频，请检查播放网络")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent || resource.byteRange != "" && resp.StatusCode != http.StatusPartialContent {
		return nil, fmt.Errorf("HLS 音频读取失败（HTTP %d）", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || int64(len(data)) > limit {
		return nil, errors.New("HLS 音频分段过大或下载中断")
	}
	return data, nil
}

func (h *subtitleHLS) cached(ctx context.Context, resource subtitleResource, limit int64) ([]byte, error) {
	key := resource.url + "\x00" + resource.byteRange
	if b := h.cache[key]; b != nil {
		return b, nil
	}
	b, err := h.fetch(ctx, resource, limit)
	if err == nil {
		if len(h.cache) >= 8 {
			clear(h.cache)
		}
		h.cache[key] = b
	}
	return b, err
}

func (h *subtitleHLS) decode(ctx context.Context, seg subtitleSegment) (SubtitlePCM, error) {
	data, err := h.fetch(ctx, seg.subtitleResource, 64<<20)
	if err != nil {
		return SubtitlePCM{}, err
	}
	if err := h.playbackPCMError(); err != nil {
		return SubtitlePCM{}, err
	}
	if seg.key != "" {
		key, err := h.cached(ctx, subtitleResource{url: seg.key}, aes.BlockSize)
		if err != nil {
			return SubtitlePCM{}, err
		}
		if err := decryptSubtitleSegment(data, key, seg.iv, seg.seq); err != nil {
			return SubtitlePCM{}, err
		}
		data = data[:len(data)-int(data[len(data)-1])]
	}
	var ext string
	var audioOffset time.Duration
	preserveSpan := seg.init.url != ""
	if seg.init.url != "" {
		init, err := h.cached(ctx, seg.init, 8<<20)
		if err != nil {
			return SubtitlePCM{}, err
		}
		data, audioOffset, err = subtitleFragmentAudio(init, data)
		if err != nil {
			return SubtitlePCM{}, err
		}
		ext = ".mp4"
	} else if ts := bareTS(data); ts != nil {
		data, audioOffset, err = subtitleTSAudio(ts)
		if err != nil {
			return SubtitlePCM{}, err
		}
		ext = ".mp4"
		preserveSpan = h.sharedSABRTS()
	} else if h.sharedSABRTS() {
		return SubtitlePCM{}, errSubtitleCodec // the explicit producer promises muxed TS bytes
	} else {
		u, _ := url.Parse(seg.url)
		ext = strings.ToLower(path.Ext(u.Path))
		data = stripSubtitleID3(data)
		if _, _, _, ok := parseADTSHeader(data); ok {
			data, err = subtitleADTSAudio(data)
			if err != nil {
				return SubtitlePCM{}, err
			}
			ext = ".mp4"
		} else if _, _, ok := parseMP3FrameHeader(data); ok && ext != ".mp2" {
			ext = ".mp3"
		} else if ext != ".aac" && ext != ".mp3" && ext != ".mp2" && ext != ".mp4" {
			return SubtitlePCM{}, errSubtitleCodec
		}
	}
	decodeCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	type result struct {
		pcm SubtitlePCM
		err error
	}
	done := make(chan result, 1)
	go func() {
		pcm, err := decodeSubtitleSegmentSpan(decodeCtx, data, ext, seg, audioOffset, preserveSpan)
		done <- result{pcm, err}
	}()
	select {
	case decoded := <-done:
		if err := h.playbackPCMError(); err != nil {
			return SubtitlePCM{}, err
		}
		return decoded.pcm, decoded.err
	case <-decodeCtx.Done():
		if ctx.Err() != nil {
			return SubtitlePCM{}, ctx.Err()
		}
		return SubtitlePCM{}, errors.New("音频解码超时，请尝试切换音轨或画质")
	}
}

func decodeSubtitleSegment(ctx context.Context, data []byte, ext string, seg subtitleSegment, audioOffset time.Duration) (SubtitlePCM, error) {
	return decodeSubtitleSegmentSpan(ctx, data, ext, seg, audioOffset, seg.init.url != "")
}

func decodeSubtitleSegmentSpan(ctx context.Context, data []byte, ext string, seg subtitleSegment, audioOffset time.Duration, preserveSpan bool) (SubtitlePCM, error) {
	file, err := os.CreateTemp("", "mydouyin-subtitle-*"+ext)
	if err != nil {
		return SubtitlePCM{}, errors.New("无法创建音频解码临时文件")
	}
	defer os.Remove(file.Name())
	_, writeErr := file.Write(data)
	if closeErr := file.Close(); writeErr != nil || closeErr != nil {
		return SubtitlePCM{}, errors.New("无法写入音频解码临时文件")
	}
	return collectSubtitleSegmentPCMSpan(seg, audioOffset, data, preserveSpan, func(emit func(time.Duration, []int16) bool) error {
		return decodeSubtitlePCM(ctx, file.Name(), 0, emit)
	})
}

// collectSubtitleSegmentPCM keeps its existing MAP/non-MAP testing contract.
func collectSubtitleSegmentPCM(seg subtitleSegment, audioOffset time.Duration, data []byte, decode func(func(time.Duration, []int16) bool) error) (SubtitlePCM, error) {
	return collectSubtitleSegmentPCMSpan(seg, audioOffset, data, seg.init.url != "", decode)
}

// Proven audio spans are anchored to the first decoder callback, including a
// negative preroll timestamp. Padding/clipping belongs to the requested Read,
// not to each video fragment. The callback seam also permits exact, portable
// timing/bounds tests without replacing a decoder globally.
func collectSubtitleSegmentPCMSpan(seg subtitleSegment, audioOffset time.Duration, data []byte, preserveSpan bool, decode func(func(time.Duration, []int16) bool) error) (SubtitlePCM, error) {
	var out SubtitlePCM
	var span, slack time.Duration
	if preserveSpan {
		var err error
		span, slack, err = subtitleFMP4PCMSpan(data, seg.dur, audioOffset)
		if err != nil {
			return SubtitlePCM{}, err
		}
	} else {
		out = newSubtitlePCM(seg.start, seg.dur)
	}
	var boundsErr error
	haveAudio := false
	err := decode(func(at time.Duration, pcm []int16) bool {
		if preserveSpan {
			if len(pcm) == 0 {
				return true
			}
			// Check callback time/count before arithmetic, padding or append.
			// A decoder going beyond its declared span is an error, never a
			// silently truncated, apparently successful subtitle interval.
			if at < -2*subtitleFMP4MaxLead || at > seg.dur+subtitleFMP4MaxLead+subtitleFMP4MaxSpill ||
				len(pcm) > int((seg.dur+subtitleFMP4MaxLead+subtitleFMP4MaxSpill)/pcmTick) {
				boundsErr = errSubtitleFMP4Span
				return false
			}
			relative := audioOffset + at
			if relative < -subtitleFMP4MaxLead || relative+time.Duration(len(pcm))*pcmTick > seg.dur+subtitleFMP4MaxSpill {
				boundsErr = errSubtitleFMP4Span
				return false
			}
			if !haveAudio {
				out = newSubtitlePCM(seg.start+relative, min(span+slack, seg.dur+subtitleFMP4MaxSpill-relative))
			}
		}
		haveAudio = haveAudio || len(pcm) > 0
		consumed := out.appendAt(seg.start+audioOffset+at, pcm)
		if preserveSpan {
			if consumed != len(pcm) {
				boundsErr = errSubtitleFMP4Span
				return false
			}
			return true
		}
		return len(out.Samples) < cap(out.Samples)
	})
	if boundsErr != nil {
		return SubtitlePCM{}, boundsErr
	}
	if err != nil && !errors.Is(err, io.EOF) {
		return SubtitlePCM{}, err
	}
	if !haveAudio {
		return SubtitlePCM{}, errSubtitleCodec
	}
	return out, nil
}

// The audio-only remux has zero-based DTS and explicit sample durations. Its
// span (including real internal holes) bounds the buffer; two access units of
// slack accommodate native codec preroll/resampling without assuming that the
// first decoded sample is at zero. Absolute lead/spill limits remain stricter.
func subtitleFMP4PCMSpan(data []byte, videoDuration, audioOffset time.Duration) (time.Duration, time.Duration, error) {
	if videoDuration <= 0 || videoDuration > 180*time.Second || audioOffset < -subtitleFMP4MaxLead || audioOffset > subtitleFMP4MaxLead {
		return 0, 0, errSubtitleFMP4Span
	}
	meta, err := parseInitTrack(data, false)
	if err != nil || meta.Timescale == 0 {
		return 0, 0, errSubtitleCodec
	}
	samples, err := ParseMoofSegment(data, meta)
	if err != nil || len(samples) == 0 {
		return 0, 0, errSubtitleCodec
	}
	maxSpan := videoDuration + subtitleFMP4MaxLead + subtitleFMP4MaxSpill
	maxTicks := int64(maxSpan/time.Second)*int64(meta.Timescale) + int64(maxSpan%time.Second)*int64(meta.Timescale)/int64(time.Second)
	var end, packet int64
	for _, sample := range samples {
		duration := int64(sample.Dur)
		if sample.DTS < 0 || duration == 0 || sample.DTS > maxTicks-duration {
			return 0, 0, errSubtitleFMP4Span
		}
		end = max(end, sample.DTS+duration)
		packet = max(packet, duration)
	}
	span := scaleSubtitleTime(end, meta.Timescale)
	packetDuration := scaleSubtitleTime(packet, meta.Timescale)
	if packetDuration > subtitleFMP4MaxLead || span <= 0 || audioOffset+span > videoDuration+subtitleFMP4MaxSpill {
		return 0, 0, errSubtitleFMP4Span
	}
	return span, 2*packetDuration + 2*pcmTick, nil
}

func decryptSubtitleSegment(data, key []byte, ivHex string, seq int64) error {
	if err := DecryptHLSSegment(data, key, ivHex, seq); err != nil {
		return err
	}
	pad := data[len(data)-1]
	if pad == 0 || pad > aes.BlockSize || !bytes.Equal(data[len(data)-int(pad):], bytes.Repeat([]byte{pad}, int(pad))) {
		return errors.New("HLS 音频分段解密失败")
	}
	return nil
}

// DecryptHLSSegment decrypts an AES-128 segment in place, its padding with it.
func DecryptHLSSegment(data, key []byte, ivHex string, seq int64) error {
	if len(key) != aes.BlockSize || len(data) == 0 || len(data)%aes.BlockSize != 0 {
		return errors.New("HLS 音频分段加密数据无效")
	}
	var iv [aes.BlockSize]byte
	if ivHex != "" {
		text := strings.TrimPrefix(strings.TrimPrefix(ivHex, "0x"), "0X")
		if len(text)%2 != 0 {
			text = "0" + text
		}
		decoded, err := hex.DecodeString(text)
		if err != nil || len(decoded) > len(iv) {
			return errors.New("HLS 音频分段 IV 无效")
		}
		copy(iv[len(iv)-len(decoded):], decoded)
	} else {
		binary.BigEndian.PutUint64(iv[8:], uint64(seq))
	}
	block, _ := aes.NewCipher(key)
	cipher.NewCBCDecrypter(block, iv[:]).CryptBlocks(data, data)
	return nil
}
