package media

import (
	"compress/gzip"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// The CCTV live streams that the MyCCTV plugin receives from the VDN API are
// H5E-encrypted at the H.264 NAL layer ("cdrm"). Their video packets are valid
// H.264 whose slice data is TEA/G-obfuscated, so a normal player decodes a
// flat grey picture while the audio plays. A platform layer running the
// official module (a hidden WebView, the desktop's or the phone's) installs the
// decryptor here. Nothing else in media needs to know where it runs.
var (
	h5eHookMu sync.RWMutex
	h5eHook   func([][]byte) ([][]byte, error)

	// CMG hook decrypts 央视频 (yangshipin) live H.264 slices, whose _web.m3u8
	// TS segments use the CMG player module rather than CNTVModule. The slice
	// output only needs Annex-B start-code escaping (no CNTV XOR unmask).
	cmgHookMu sync.RWMutex
	cmgHook   func([][]byte) ([][]byte, error)
)

// SetH5EDecryptNals installs the H5E slice-NAL decryptor. Each NAL is a raw
// H.264 NAL unit starting with its header byte (start code removed). The
// returned slice must have the same order; a NAL may shrink when emulation
// prevention bytes are removed. Passing nil clears the hook.
func SetH5EDecryptNals(fn func([][]byte) ([][]byte, error)) {
	h5eHookMu.Lock()
	h5eHook = fn
	h5eHookMu.Unlock()
}

func h5eDecryptNALs(nals [][]byte) ([][]byte, error) {
	h5eHookMu.RLock()
	fn := h5eHook
	h5eHookMu.RUnlock()
	if fn == nil {
		return nil, errors.New("media: H5E decryptor unavailable")
	}
	out, err := fn(nals)
	if err != nil {
		return nil, err
	}
	if len(out) != len(nals) {
		return nil, errors.New("media: H5E decryptor returned the wrong NAL count")
	}
	return out, nil
}

// H5EAvailable reports whether this app can decrypt CCTV H5E live video. The
// plugin host tells plugins through host.config().cctvH5E.
func H5EAvailable() bool {
	h5eHookMu.RLock()
	defer h5eHookMu.RUnlock()
	return h5eHook != nil
}

// SetCMGDecryptNals installs the CMG slice-NAL decryptor for 央视频 live
// segments. Passing nil clears the hook.
func SetCMGDecryptNals(fn func([][]byte) ([][]byte, error)) {
	cmgHookMu.Lock()
	cmgHook = fn
	cmgHookMu.Unlock()
}

// CMGAvailable reports whether this app can decrypt 央视频 live video.
func CMGAvailable() bool {
	cmgHookMu.RLock()
	defer cmgHookMu.RUnlock()
	return cmgHook != nil
}

func cmgDecryptNALs(nals [][]byte) ([][]byte, error) {
	cmgHookMu.RLock()
	fn := cmgHook
	cmgHookMu.RUnlock()
	if fn == nil {
		return nil, errors.New("media: CMG decryptor unavailable")
	}
	out, err := fn(nals)
	if err != nil {
		return nil, err
	}
	if len(out) != len(nals) {
		return nil, errors.New("media: CMG decryptor returned the wrong NAL count")
	}
	return out, nil
}

// cctvH5ESource reports whether a registered stream URL names CCTV's H5E
// encrypted video family. Those are the VDN "cdrm" paths; the public clear
// replacements the plugin also offers never match.
func cctvH5ESource(raw string) bool {
	s := strings.ToLower(raw)
	return strings.Contains(s, "cdrm") || strings.Contains(s, "cctvwbcd")
}

// yspCMGSource reports whether a registered stream URL is a CMG-encrypted
// 央视频 live HLS playlist on CCTV's yangshipin CDN. Only "_web.m3u8" media
// playlists carry CMG-encrypted TS slices; clear channels on *.ysp.cctv.cn
// (such as 天津卫视 / 新疆卫视 ".m3u8" or 吉林卫视 / 中国教育1 "_fhd.m3u8"),
// GDTv, and clear CNTV playlists never match.
func yspCMGSource(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u == nil || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if host != "ysp.cctv.cn" && !strings.HasSuffix(host, ".ysp.cctv.cn") {
		return false
	}
	return strings.HasSuffix(strings.ToLower(u.Path), "_web.m3u8")
}

// serveH5ESegment fetches a full live TS segment, decrypts its H5E slices and
// serves the clear TS. It is used only for routes carrying CCTV H5E video.
func (route *proxyRoute) serveH5ESegment(ctx context.Context, w http.ResponseWriter, r *http.Request, target string) {
	route.serveEncryptedLiveSegment(ctx, w, r, target, decryptH5ELiveTS)
}

// serveCMGSegment fetches a full 央视频 live TS segment, decrypts its CMG slices
// and serves the clear TS.
func (route *proxyRoute) serveCMGSegment(ctx context.Context, w http.ResponseWriter, r *http.Request, target string) {
	route.serveEncryptedLiveSegment(ctx, w, r, target, decryptCMGLiveTS)
}

func (route *proxyRoute) serveEncryptedLiveSegment(ctx context.Context, w http.ResponseWriter, r *http.Request, target string, decrypt func([]byte) ([]byte, bool)) {
	upReq, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	route.applyHeaders(upReq.Header, upReq.URL)
	resp, err := fetch(route.client, upReq)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		http.Error(w, "upstream HTTP "+http.StatusText(resp.StatusCode), http.StatusBadGateway)
		return
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxTSSegmentSize+1))
	if err != nil || len(data) > maxTSSegmentSize {
		http.Error(w, "segment read failed", http.StatusBadGateway)
		return
	}
	if len(data) > 2 && data[0] == 0x1f && data[1] == 0x8b && data[2] == 0x08 {
		zr, err := gzip.NewReader(strings.NewReader(string(data)))
		if err == nil {
			if plain, rerr := io.ReadAll(io.LimitReader(zr, maxTSSegmentSize+1)); rerr == nil && len(plain) <= maxTSSegmentSize {
				data = plain
			}
			_ = zr.Close()
		}
	}
	if off := tsStart(data[:min(len(data), 4096)]); off > 0 {
		data = data[off:]
	}
	route.noteBytes(len(data))
	dec, ok := decrypt(data)
	if dec == nil {
		http.Error(w, "live video segment processing failed", http.StatusBadGateway)
		return
	}
	if ok {
		data = dec
	}
	route.sampleSegmentAudio(data, "ts")
	serveBytesWithRange(w, r, "video/mp2t", data)
}

type h5eSpan struct {
	pktOff      int
	payloadSize int
}

type h5eNAL struct {
	sc    []byte
	nal   []byte
	slice bool // type 1/5, whose bytes can change
	feed  bool // SPS, and slices over 128 bytes: what the official player hands the module
	out   []byte
}

type h5ePESPlan struct {
	spans  []h5eSpan
	pesHdr []byte
	lead   []byte
	nals   []h5eNAL
}

// h5eVideoPID finds the PID whose PES stream_id is a video stream (0xE0-0xEF).
func h5eVideoPID(data []byte) int {
	counts := map[int]int{}
	for off := 0; off+188 <= len(data); off += 188 {
		if data[off] != 0x47 {
			continue
		}
		pid := int(data[off+1]&0x1f)<<8 | int(data[off+2])
		if data[off+1]&0x40 == 0 {
			continue
		}
		afc := (data[off+3] & 0x30) >> 4
		if afc == 0 || afc == 2 {
			continue
		}
		pi := 4
		if afc != 1 {
			pi = 5 + int(data[off+4])
		}
		if pi+4 > 188 {
			continue
		}
		p := data[off+pi : off+pi+4]
		if p[0] == 0 && p[1] == 0 && p[2] == 1 && p[3] >= 0xE0 && p[3] <= 0xEF {
			counts[pid]++
		}
	}
	best, bestN := -1, 0
	for pid, n := range counts {
		if n > bestN {
			best, bestN = pid, n
		}
	}
	return best
}

func h5eParsePES(pes []byte, spans []h5eSpan) (h5ePESPlan, bool) {
	plan := h5ePESPlan{spans: spans}
	baseSkip := 0
	if len(pes) >= 9 && pes[0] == 0 && pes[1] == 0 && pes[2] == 1 {
		baseSkip = 9 + int(pes[8])
	}
	if baseSkip > len(pes) {
		return plan, false
	}
	plan.pesHdr = append([]byte(nil), pes[:baseSkip]...)
	es := pes[baseSkip:]

	type start struct{ pos, n int }
	var starts []start
	for i := 0; i+3 <= len(es); {
		if i+4 <= len(es) && es[i] == 0 && es[i+1] == 0 && es[i+2] == 0 && es[i+3] == 1 {
			starts = append(starts, start{i, 4})
			i += 4
		} else if es[i] == 0 && es[i+1] == 0 && es[i+2] == 1 {
			starts = append(starts, start{i, 3})
			i += 3
		} else {
			i++
		}
	}
	if len(starts) == 0 {
		return plan, false
	}
	plan.lead = append([]byte(nil), es[:starts[0].pos]...)
	hasSlice := false
	for i, st := range starts {
		end := len(es)
		if i+1 < len(starts) {
			end = starts[i+1].pos
		}
		nalStart := st.pos + st.n
		if nalStart >= end {
			continue
		}
		nal := append([]byte(nil), es[nalStart:end]...)
		ntype := nal[0] & 0x1f
		slice := ntype == 1 || ntype == 5
		if slice {
			hasSlice = true
		}
		feed := (slice && len(nal) > 128) || ntype == 7
		plan.nals = append(plan.nals, h5eNAL{sc: append([]byte(nil), es[st.pos:nalStart]...), nal: nal, slice: slice, feed: feed, out: nal})
	}
	if !hasSlice {
		return plan, false
	}
	return plan, true
}

// H5EMediaTag is the media tag the module is initialized with. The official
// player keys both CNTV_InitPlayer and the slice unmasking on it.
const H5EMediaTag = "h5player_player"

// h5eEscapeStartCodes makes a module output safe inside an Annex B stream.
// The official player puts that output in MP4 samples, where the decoder
// reads its 00 00 03 as emulation prevention and an in-NAL 00 00 01 as data;
// only the latter would end the NAL early in a TS, so only 00 00 00-02 gain
// an 03.
func h5eEscapeStartCodes(nal []byte) []byte {
	out := make([]byte, 0, len(nal)+8)
	zeros := 0
	for _, b := range nal {
		if zeros >= 2 && b <= 2 {
			out = append(out, 3)
			zeros = 0
		}
		out = append(out, b)
		if b == 0 {
			zeros++
		} else {
			zeros = 0
		}
	}
	return out
}

// h5eUnmaskSlice is the official remux pass over a decrypted live slice
// (liveVersion 2, the version every channel served as of 2026-12-16): the 16
// bytes at the middle of the module's output are still XOR-masked with an
// xorshift stream seeded by the FNV-1a hash of the media tag.
func h5eUnmaskSlice(dec []byte) []byte {
	out := append([]byte(nil), dec...)
	tag := []byte(H5EMediaTag)
	s := uint32(2166136261)
	for _, b := range tag {
		s = (s ^ uint32(b)) * 16777619
	}
	mid := len(out) >> 1
	for r := 0; r < 16 && mid+r < len(out); r++ {
		s ^= s << 13
		s ^= s >> 17
		s ^= s << 5
		p := byte(31*(s&255) + uint32(tag[r%len(tag)]))
		out[mid+r] ^= p
	}
	return h5eEscapeStartCodes(out)
}

func h5eNormalizeSPS(nal []byte) []byte {
	out := append([]byte(nil), nal...)
	if len(out) >= 3 && out[0]&0x1f == 7 {
		// profile_idc is byte 1; byte 2 holds the constraint flags plus the
		// two reserved bits. VideoToolbox rejects the live stream's reserved
		// bits (0x02), while the official transmuxer clears them (avc1.640028).
		out[2] &= 0xFC
	}
	return out
}

// decryptH5ELiveTS decrypts every H.264 slice NAL of a live TS segment in
// place and rebuilds each PES with adaptation-field stuffing to absorb the
// shorter payloads. Unchanged streams return the original data and false.
// A failed transformation returns nil to prevent serving broken video.
func decryptH5ELiveTS(data []byte) ([]byte, bool) {
	return decryptLiveTSKind(data, false)
}

// decryptCMGLiveTS decrypts 央视频 CMG-encrypted live TS segments. Unlike CNTV
// liveVersion 2, CMG feeds every slice NAL regardless of size, decrypts them in
// one pass with no middle-block XOR unmask, and clears SPS byte 2 in place
// (matching the official hls.cmg remuxer).
func decryptCMGLiveTS(data []byte) ([]byte, bool) {
	return decryptLiveTSKind(data, true)
}

const h5eTailWindow = 8192

// h5eCountPrefixEPB counts 00 00 03 {00..03} occurrences whose 0x03 byte
// lies strictly before limit.
func h5eCountPrefixEPB(b []byte, limit int) int {
	if limit <= 0 {
		return 0
	}
	count := 0
	for i := 0; i+2 < limit && i+4 <= len(b); {
		if b[i] == 0 && b[i+1] == 0 && b[i+2] == 3 && b[i+3] <= 3 {
			count++
			i += 3
			continue
		}
		i++
	}
	return count
}

// h5ePrepareSliceForModule works around a window mismatch in CNTV_jsdecLive8:
// it counts every 00 00 03 {00..03} across [0, len) to compute the returned
// length (and zeroes that many trailing bytes), but only removes the 0x03
// emulation-prevention byte when its index satisfies pos+2 >= len-8192.
// For slices longer than 8192 bytes, collapse each prefix 00 00 03 03 once to
// 00 00 03 and append one trailing zero byte per remaining prefix
// 00 00 03 {00..03} so the module trims padding instead of real slice data.
func h5ePrepareSliceForModule(nal []byte) []byte {
	if len(nal) <= h5eTailWindow {
		return nal
	}
	origLimit := len(nal) - h5eTailWindow
	if h5eCountPrefixEPB(nal, origLimit) == 0 {
		return nal
	}
	mod := make([]byte, 0, len(nal))
	stripped := map[int]bool{}
	drops := 0
	for i := 0; i < len(nal); {
		if i+2 < origLimit && i+4 <= len(nal) && nal[i] == 0 && nal[i+1] == 0 && nal[i+2] == 3 && nal[i+3] == 3 {
			stripped[len(mod)] = true
			mod = append(mod, 0, 0, 3)
			drops++
			i += 4
			continue
		}
		mod = append(mod, nal[i])
		i++
	}
	for {
		pad := drops
		for {
			next := h5eCountPrefixEPB(mod, len(mod)+pad-h5eTailWindow)
			if next == pad {
				break
			}
			pad = next
		}
		limit := len(mod) + pad - h5eTailWindow
		collapsed := false
		for i := 0; i+4 <= len(mod) && i+2 < limit; i++ {
			if !stripped[i] && mod[i] == 0 && mod[i+1] == 0 && mod[i+2] == 3 && mod[i+3] == 3 {
				mod = append(mod[:i+3], mod[i+4:]...)
				nextStripped := make(map[int]bool, len(stripped)+1)
				nextStripped[i] = true
				for k := range stripped {
					if k > i {
						nextStripped[k-1] = true
					} else {
						nextStripped[k] = true
					}
				}
				stripped = nextStripped
				drops++
				collapsed = true
				break
			}
		}
		if !collapsed {
			if pad > 0 {
				mod = append(mod, make([]byte, pad)...)
			}
			return mod
		}
	}
}

func decryptLiveTSKind(data []byte, cmg bool) ([]byte, bool) {
	available := H5EAvailable()
	if cmg {
		available = CMGAvailable()
	}
	if len(data) < 188 || !available {
		return data, false
	}
	out := append([]byte(nil), data...)
	vpid := h5eVideoPID(out)
	if vpid < 0 {
		return data, false
	}
	var plans []h5ePESPlan
	var pes []byte
	var spans []h5eSpan
	flush := func() {
		if len(pes) == 0 {
			return
		}
		if plan, ok := h5eParsePES(pes, spans); ok {
			plans = append(plans, plan)
		}
		pes = nil
		spans = nil
	}
	for off := 0; off+tsPacketSize <= len(out); off += tsPacketSize {
		if out[off] != 0x47 {
			continue
		}
		pid := int(out[off+1]&0x1f)<<8 | int(out[off+2])
		if pid != vpid {
			continue
		}
		payload, ok := tsPayload(out[off : off+tsPacketSize])
		if !ok {
			continue
		}
		if out[off+1]&0x40 != 0 {
			flush()
		}
		pes = append(pes, payload...)
		spans = append(spans, h5eSpan{pktOff: off, payloadSize: len(payload)})
	}
	flush()
	if cmg {
		// CMG-encrypted streams mark SPS byte 2 reserved_zero_2bits (0x03).
		// If an SPS is present with those bits already clear, this segment is
		// standard unencrypted H.264 and must be passed through untouched.
		sawSPS, encryptedSPS := false, false
		for i := range plans {
			for j := range plans[i].nals {
				nal := plans[i].nals[j].nal
				nt := nal[0] & 0x1f
				if nt == 7 && len(nal) >= 3 {
					sawSPS = true
					if nal[2]&0x03 != 0 {
						encryptedSPS = true
					}
				}
				plans[i].nals[j].feed = nt == 1 || nt == 5
			}
		}
		if sawSPS && !encryptedSPS {
			return data, false
		}
	}
	if len(plans) == 0 {
		return data, false
	}

	// Feed the SPS and the slices over 128 bytes in stream order, as the
	// official player does; it leaves smaller slices in the clear. The SPS
	// comes back unchanged and is fed only for the module's state.
	var all [][]byte
	for i := range plans {
		for j := range plans[i].nals {
			n := &plans[i].nals[j]
			if n.feed {
				if !cmg && n.slice {
					all = append(all, h5ePrepareSliceForModule(n.nal))
				} else {
					all = append(all, n.nal)
				}
			}
		}
	}
	started := time.Now()
	var dec [][]byte
	var err error
	if cmg {
		dec, err = cmgDecryptNALs(all)
	} else {
		dec, err = h5eDecryptNALs(all)
	}
	if err != nil {
		VideoDiagf("live slice decrypt failed (cmg=%v) nals=%d: %v", cmg, len(all), err)
		return nil, false
	}
	for _, nal := range dec {
		if len(nal) == 0 {
			VideoDiagf("live video segment has an empty NAL")
			return nil, false
		}
	}
	VideoDiagf("live slice decrypt (cmg=%v) nals=%d in %s", cmg, len(all), time.Since(started).Round(time.Millisecond))
	k := 0
	changed := false
	for i := range plans {
		for j := range plans[i].nals {
			n := &plans[i].nals[j]
			if cmg {
				switch n.nal[0] & 0x1f {
				case 1, 5:
					raw := dec[k]
					k++
					n.out = h5eEscapeStartCodes(raw)
				case 7:
					n.out = h5eNormalizeSPS(n.nal)
				default:
					n.out = n.nal
				}
				if (n.slice || n.nal[0]&0x1f == 7) && string(n.out) != string(n.nal) {
					changed = true
				}
				continue
			}
			if !n.feed {
				continue
			}
			raw := dec[k]
			k++
			switch n.nal[0] & 0x1f {
			case 1, 5:
				n.out = h5eUnmaskSlice(raw)
			case 7:
				n.out = h5eNormalizeSPS(n.nal)
			default:
				n.out = raw
			}
			if (n.slice || n.nal[0]&0x1f == 7) && string(n.out) != string(n.nal) {
				changed = true
			}
		}
	}
	if !changed {
		return data, false
	}

	for i := range plans {
		if !plans[i].writePES(out) {
			// Nothing has been published yet. Never return a partial segment.
			return nil, false
		}
	}
	return out, true
}

// writePES repacks the finished Annex B video into the original TS packets.
// Keep at least one payload byte per packet so the original continuity
// counters remain valid, including across adjacent HLS segments.
func (plan *h5ePESPlan) writePES(out []byte) bool {
	capacity := 0
	for _, sp := range plan.spans {
		capacity += sp.payloadSize
	}
	pes := make([]byte, 0, capacity)
	pes = append(pes, plan.pesHdr...)
	pes = append(pes, plan.lead...)
	for _, n := range plan.nals {
		pes = append(pes, n.sc...)
		pes = append(pes, n.out...)
	}
	if len(pes) > capacity {
		// A growing sample can use a padding-only adaptation field. Leave
		// packets carrying a PCR, a random-access indicator or other flags alone.
		for i := len(plan.spans) - 1; i >= 0 && len(pes) > capacity; i-- {
			sp := &plan.spans[i]
			pkt := out[sp.pktOff : sp.pktOff+tsPacketSize]
			if pkt[3]&0x20 == 0 || pkt[4] > 0 && pkt[5] != 0 {
				continue
			}
			padding := 1 + int(pkt[4])
			grow := min(len(pes)-capacity, padding)
			if grow == padding {
				pkt[3] &^= 0x20
			} else {
				pkt[4] -= byte(grow)
			}
			sp.payloadSize += grow
			capacity += grow
		}
	}
	if len(pes) > capacity || len(pes) < len(plan.spans) {
		VideoDiagf("live video PES does not fit: %d bytes in %d packets with %d bytes capacity", len(pes), len(plan.spans), capacity)
		return false
	}
	// PES_packet_length counts bytes after the first six. Video can also
	// specify zero for unbounded length, including samples over 64 KiB.
	if len(plan.pesHdr) >= 6 && binary.BigEndian.Uint16(pes[4:6]) != 0 {
		size := len(pes) - 6
		if size > 0xffff {
			size = 0
		}
		binary.BigEndian.PutUint16(pes[4:6], uint16(size))
	}
	for i, sp := range plan.spans {
		pkt := out[sp.pktOff : sp.pktOff+tsPacketSize]
		remaining := len(plan.spans) - i - 1
		take := min(sp.payloadSize, len(pes)-remaining)
		start := tsPacketSize - take
		if take < sp.payloadSize {
			// Grow the adaptation field without overwriting PCR or flags.
			// A previously empty field needs a new, zeroed flags byte.
			oldStart := tsPacketSize - sp.payloadSize
			pkt[3] |= 0x20
			pkt[4] = byte(start - 5)
			if oldStart <= 5 && start > 5 {
				pkt[5] = 0
			}
			for j := max(oldStart, 6); j < start; j++ {
				pkt[j] = 0xff
			}
		}
		copy(pkt[start:], pes[:take])
		pes = pes[take:]
	}
	return true
}
