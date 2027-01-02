package aisub

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"douyin/internal/media"
)

const (
	lookAhead              = 20 * time.Second
	vodChunk               = 11 * time.Second
	liveChunk              = 4500 * time.Millisecond
	pcmFrame               = time.Second / media.SubtitleSampleRate
	defaultChunkRetryDelay = 250 * time.Millisecond
	maxChunkRetries        = 2
	maxStartupFailures     = 2
	maxMidPlaybackFailures = 4
)

type timeRange struct{ start, end time.Duration }

// liveCueClock orders uncalibrated live results using playback progress. This
// queue clock does not establish when the source audio is actually heard.
// Source timestamps stay intact for translation and subtitle export.
type liveCueClock struct {
	cueAt, playheadAt, end time.Duration
	ready                  bool
}

func (c liveCueClock) position(at time.Duration) time.Duration {
	if !c.ready {
		return at
	}
	return min(at, c.cueAt+max(0, at-c.playheadAt))
}

func (c *liveCueClock) append(cues []Cue, at time.Duration) {
	if len(cues) == 0 {
		return
	}
	start, end := cues[0].Start, cues[0].End
	for _, cue := range cues[1:] {
		start, end = min(start, cue.Start), max(end, cue.End)
	}
	// A fast result queues behind unread lines. A late result may restart in
	// the elapsed silence, but never before the previous batch's final end.
	if !c.ready || c.position(at) >= c.end {
		c.cueAt = max(c.end, start)
		c.playheadAt = max(at, c.cueAt)
		c.ready = true
	}
	c.end = max(c.end, end)
}

type translationJob struct {
	cues      []Cue
	preceding []string
	detected  string
	queuedAt  time.Time
}

type subtitleSession struct {
	ctx         context.Context
	cancel      context.CancelFunc
	onUpdate    func()
	store       *CueStore
	live        bool
	wake        chan struct{}
	retryDelay  time.Duration
	diagnostics *sessionDiagnostics

	mu            sync.Mutex
	status        Status
	chunkWarn     string
	transWarn     string
	at            time.Duration
	ready         bool
	paused        bool
	window        timeRange
	stopWork      context.CancelFunc
	liveClock     liveCueClock
	playbackTimed bool
	liveSeek      bool
}

func newSession(parent context.Context, cfg Config, src StreamSource, open func(context.Context, StreamSource) (subtitleAudio, error), freeHTTP *http.Client, retryDelay time.Duration, onUpdate func()) *subtitleSession {
	if retryDelay <= 0 {
		retryDelay = defaultChunkRetryDelay
	}
	ctx, cancel := context.WithCancel(parent)
	s := &subtitleSession{
		ctx: ctx, cancel: cancel, onUpdate: onUpdate, store: NewCueStore(), live: src.Live,
		status: Status{Kind: StatusPreparing}, wake: make(chan struct{}, 1), retryDelay: retryDelay,
		diagnostics: newSessionDiagnostics(src),
	}
	go s.run(cfg, src, open, freeHTTP)
	return s
}

func (s *subtitleSession) UpdatePlayhead(at time.Duration, paused bool) {
	at = max(0, at.Truncate(pcmFrame))
	s.mu.Lock()
	wake := !s.ready || (!s.live || s.playbackTimed) && (at != s.at || paused != s.paused)
	reposition := s.live && s.playbackTimed && s.ready && (at < s.at-time.Second || at > s.at+lookAhead)
	s.ready, s.at, s.paused = true, at, paused
	if reposition {
		// A native DVR can open at zero before reporting its actual near-head
		// position. Explicit seeks can also jump on its authoritative clock.
		// Do not scan hours of stale audio or continue a pre-seek read.
		s.liveSeek = true
		if s.stopWork != nil {
			s.stopWork()
		}
	}
	if !s.live && s.stopWork != nil && (at < s.window.start-time.Second || at >= s.window.end) {
		s.stopWork()
	}
	s.mu.Unlock()
	if wake {
		select {
		case s.wake <- struct{}{}:
		default:
		}
	}
}

func (s *subtitleSession) Snapshot(at time.Duration) (Status, Cue, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.status
	st.CueCount, st.AheadTo = s.store.Stats()
	if s.live && !s.playbackTimed {
		// Do not alternate between the source and delayed clocks on gaps: that
		// can display a later line and then replay an earlier one. Following the
		// player also freezes subtitles naturally during pause or buffering.
		at = s.liveClock.position(at)
	}
	// Keep the chosen clock and cue lookup atomic with batch publication. A
	// late batch must not become visible using the previous batch's clock.
	cue, ok := s.store.Active(at)
	if s.live && s.playbackTimed && !ok && st.Kind == StatusRunning && at > st.AheadTo+500*time.Millisecond {
		st.Detail = strings.TrimSpace(st.Detail + "\nAI 字幕正在追赶播放，暂不显示过时字幕")
	}
	return st, cue, ok
}

func (s *subtitleSession) Cues() []Cue { return s.store.Cues() }
func (s *subtitleSession) Close()      { s.cancel() }

func (s *subtitleSession) notify() {
	if s.onUpdate != nil && s.ctx.Err() == nil {
		s.onUpdate()
	}
}

func (s *subtitleSession) syncDetailLocked() bool {
	if s.status.Kind == StatusError {
		return false
	}
	detail := s.chunkWarn
	if detail == "" {
		detail = s.transWarn
	}
	if s.status.Detail == detail {
		return false
	}
	s.status.Detail = detail
	return true
}

func (s *subtitleSession) fail(err error) {
	s.mu.Lock()
	s.status.Kind, s.status.Detail = StatusError, err.Error()
	s.mu.Unlock()
	s.notify()
}

func (s *subtitleSession) run(cfg Config, src StreamSource, open func(context.Context, StreamSource) (subtitleAudio, error), freeHTTP *http.Client) {
	if cfg.LocalASR || cfg.TranslateMode == TranslateLocal {
		cfg.workers = &localWorkers{}
		defer cfg.workers.speech.close()
	}
	s.notify()
	select {
	case <-s.ctx.Done():
		return
	case <-s.wake:
	}
	audio, err := open(s.ctx, src)
	if err != nil {
		s.fail(err)
		return
	}
	defer audio.Close()
	if clock, ok := audio.(interface{ PlaybackTimeline() bool }); ok {
		playbackTimed := clock.PlaybackTimeline()
		s.mu.Lock()
		s.playbackTimed = playbackTimed
		s.mu.Unlock()
	}
	if src.Live {
		clock := playbackClockDiagnostics(audio)
		// Fixed capability codes only: ordinary logs must not contain the
		// stream address, request headers, recognition input or its transcript.
		log.Printf("aisub: live clock mode=%s reason=%s segments=%d", clock.Mode, clock.Reason, clock.SegmentCount)
	}
	client := configuredClient(src.Client)
	var jobs chan translationJob
	if cfg.TranslateMode != TranslateOff {
		jobs = make(chan translationJob, 8)
		defer close(jobs)
		t := translator{cfg: cfg, http: client}
		if cfg.TranslateMode == TranslateFree {
			if freeHTTP != nil {
				t.free = newFreeTranslator(freeHTTP, 20*time.Second)
			} else {
				t.free = freeTranslation
			}
		}
		go s.translate(t, jobs)
	}

	var coverage []timeRange
	var liveAt, endOfAudio time.Duration
	var audioEnded, everSucceeded bool
	var consecutiveFailures int
	s.mu.Lock()
	liveAt = s.at
	s.mu.Unlock()
	for s.ctx.Err() == nil {
		clockChanged := s.refreshPlaybackTimeline(audio)
		s.mu.Lock()
		if clockChanged {
			coverage = nil
			liveAt = s.at
		}
		at := s.at
		if src.Live && s.playbackTimed && s.liveSeek {
			liveAt, s.liveSeek = at, false
		}
		start, end := uncovered(coverage, at, at+lookAhead+2*time.Second)
		if src.Duration > 0 {
			end = min(end, src.Duration.Truncate(pcmFrame))
		}
		if audioEnded {
			end = min(end, endOfAudio)
		}
		if src.Live {
			start, end = liveAt, liveAt+liveChunk
		}
		if start >= end || !src.Live && start >= at+15*time.Second || src.Live && s.playbackTimed && start >= at+lookAhead {
			s.mu.Unlock()
			select {
			case <-s.ctx.Done():
				return
			case <-s.wake:
				continue
			}
		}
		ctx, cancel := context.WithCancel(s.ctx)
		s.window, s.stopWork = timeRange{at, at + lookAhead + 2*time.Second}, cancel
		s.mu.Unlock()

		length := min(end-start, vodChunk)
		res := s.readAndTranscribeChunk(ctx, audio, client, cfg, src.Live, start, length, everSucceeded)
		s.mu.Lock()
		if res.clockChanged {
			coverage = nil
			liveAt = s.at
		}
		obsolete := ctx.Err() != nil
		s.stopWork = nil
		cancel()
		if obsolete {
			s.mu.Unlock()
			continue
		}
		if res.err != nil {
			clockInfo := ""
			if src.Live {
				clock := playbackClockDiagnostics(audio)
				clockInfo = fmt.Sprintf(" playhead=%.2f clock=%s reason=%s", s.at.Seconds(), clock.Mode, clock.Reason)
			}
			log.Printf("aisub: chunk %.2f..%.2f failed: %v%s", start.Seconds(), (start + length).Seconds(), res.err, clockInfo)
			consecutiveFailures++
			limit := maxMidPlaybackFailures
			if !everSucceeded {
				limit = maxStartupFailures
			}
			if res.permanent || (!everSucceeded && !res.audioOK) || consecutiveFailures >= limit {
				s.mu.Unlock()
				s.fail(res.err)
				return
			}
			skippedEnd := max(start+length, res.chunk.End)
			coverage = addCoverage(coverage, timeRange{start, skippedEnd})
			liveAt = skippedEnd
			changed := s.status.Kind != StatusRunning
			s.status.Kind = StatusRunning
			s.chunkWarn = "当前片段识别失败，后续将自动恢复：" + res.err.Error()
			changed = s.syncDetailLocked() || changed
			s.mu.Unlock()
			if changed {
				s.notify()
			}
			continue
		}
		if !src.Live && res.eof {
			// EOF after a seek past the media only bounds audio length from above.
			endOfAudio, audioEnded = max(start, res.chunk.End), true
		}
		processed := max(start, res.chunk.End)
		everSucceeded = true
		consecutiveFailures = 0
		coverage = addCoverage(coverage, timeRange{start, processed})
		liveAt = processed
		cues := res.reply.cues(res.chunk)
		var preceding []string
		if cfg.TranslateMode == TranslateLLM && len(cues) > 0 {
			preceding = s.store.preceding(cues[0].Start)
		}
		added := s.store.Append(cues...)
		s.store.SetAhead(processed)
		changed := s.status.Kind != StatusRunning
		s.status.Kind = StatusRunning
		s.chunkWarn = cfg.localASRWarning()
		changed = s.syncDetailLocked() || changed
		if res.reply.Language != "" && s.status.DetectedLang != res.reply.Language {
			s.status.DetectedLang = res.reply.Language
			changed = true
		}
		if s.live && !s.playbackTimed && added > 0 {
			s.liveClock.append(cues, s.at)
		}
		detected := s.status.DetectedLang
		s.mu.Unlock()
		if changed || added > 0 || processed > start {
			s.notify()
		}
		if jobs != nil && added > 0 {
			select {
			case jobs <- translationJob{cues: cues, preceding: preceding, detected: detected, queuedAt: time.Now()}:
			case <-s.ctx.Done():
				return
			}
		}
	}
}

type chunkResult struct {
	chunk        media.SubtitlePCM
	reply        transcription
	err          error
	permanent    bool
	audioOK      bool
	eof          bool
	clockChanged bool
}

func (s *subtitleSession) readAndTranscribeChunk(ctx context.Context, audio subtitleAudio, client *http.Client, cfg Config, live bool, start, length time.Duration, everSucceeded bool) (result chunkResult) {
	clockChanged := s.refreshPlaybackTimeline(audio)
	defer func() { result.clockChanged = clockChanged }()
	started := time.Now()
	var timing diagnosticTiming
	if s.diagnostics != nil || live && cfg.LocalASR {
		timing.ReadStarted = started
		s.mu.Lock()
		timing.PlayheadBefore = s.at
		timing.PlaybackTimeline = s.playbackTimed
		s.mu.Unlock()
	}
	var chunk media.SubtitlePCM
	var readErr error
	for attempt := 0; ; attempt++ {
		readCtx, stopRead := context.WithTimeout(ctx, 35*time.Second)
		chunk, readErr = audio.Read(readCtx, start, length)
		// A shared HLS read can recover using the legacy reader in this same
		// call. Its returned PCM must not enter ASR or publication as shared.
		clockChanged = s.refreshPlaybackTimeline(audio) || clockChanged
		s.mu.Lock()
		timing.PlaybackTimeline = s.playbackTimed
		s.mu.Unlock()
		timedOut := errors.Is(readErr, context.DeadlineExceeded) && ctx.Err() == nil
		stopRead()
		if timedOut {
			readErr = errors.New("读取音频超时，请检查播放网络或切换音轨")
		}
		if ctx.Err() != nil {
			return chunkResult{err: ctx.Err()}
		}
		if readErr == nil {
			if live && len(chunk.Samples) == 0 {
				readErr = errors.New("直播音频已中断，请重新打开 AI 字幕")
			} else if !live && max(start, chunk.End) == start {
				readErr = errors.New("音频解码器未返回可用的媒体时间")
			}
		}
		if readErr == nil || errors.Is(readErr, io.EOF) {
			break
		}
		if attempt >= maxChunkRetries || !sleepContext(ctx, s.retryDelay*time.Duration(attempt+1)) {
			return chunkResult{chunk: chunk, err: readErr}
		}
	}

	readTime := time.Since(started)
	timing.ReadFinished = started.Add(readTime)
	isEOF := errors.Is(readErr, io.EOF)
	var reply transcription
	speech := hasSpeechEnergy(chunk.Samples)
	if speech {
		if !live && !isEOF {
			cutAtPause(&chunk)
		}
		for attempt := 0; ; attempt++ {
			var asrErr error
			reply, asrErr = transcribe(ctx, client, cfg, chunk.Samples)
			if asrErr == nil {
				break
			}
			if ctx.Err() != nil {
				return chunkResult{chunk: chunk, err: ctx.Err(), audioOK: true, eof: isEOF}
			}
			if cfg.LocalASR || isPermanentASRError(asrErr, everSucceeded) {
				return chunkResult{chunk: chunk, err: asrErr, permanent: true, audioOK: true, eof: isEOF}
			}
			if attempt >= maxChunkRetries || !sleepContext(ctx, s.retryDelay*time.Duration(attempt+1)) {
				return chunkResult{chunk: chunk, err: asrErr, audioOK: true, eof: isEOF}
			}
		}
	}
	if s.diagnostics != nil || live && cfg.LocalASR {
		timing.RecognizedAt = time.Now()
		timing.PlaybackClock = playbackClockDiagnostics(audio)
		s.mu.Lock()
		timing.PlayheadAfter = s.at
		s.mu.Unlock()
	}
	if cfg.LocalASR {
		candidates, filtered := reply.cuesWithStats(chunk)
		device := ""
		if cfg.workers != nil {
			device = cfg.workers.speech.device
		}
		progress := ""
		if live {
			// Media positions and fixed capability codes only; never speech,
			// transcripts, addresses or headers in the ordinary playback log.
			progress = fmt.Sprintf(" playhead=%.2f..%.2f clock=%s reason=%s", timing.PlayheadBefore.Seconds(), timing.PlayheadAfter.Seconds(), timing.PlaybackClock.Mode, timing.PlaybackClock.Reason)
			if len(candidates) > 0 {
				first, last, expired := candidates[0].Start, candidates[0].End, 0
				for _, cue := range candidates {
					first, last = min(first, cue.Start), max(last, cue.End)
					if cue.End <= timing.PlayheadAfter {
						expired++
					}
				}
				progress += fmt.Sprintf(" cue_span=%.2f..%.2f expired_cues=%d", first.Seconds(), last.Seconds(), expired)
			}
		}
		log.Printf("aisub: %s chunk=%.2f..%.2f read=%s asr=%s speech=%t rms=%.5f cues=%d raw_segments=%d nonempty_segments=%d drop_empty=%d drop_nospeech=%d drop_time=%d drop_outside=%d text_fallback=%t lang=%q device=%q%s",
			cfg.LocalModel(false).Name, chunk.Start.Seconds(), chunk.End.Seconds(), readTime.Round(time.Millisecond),
			(time.Since(started) - readTime).Round(time.Millisecond), speech, rms(chunk.Samples), filtered.Accepted,
			filtered.RawSegments, filtered.NonemptySegments, filtered.DropEmpty, filtered.DropNoSpeech, filtered.DropInvalidTime, filtered.DropOutsideInput, filtered.TextFallback,
			reply.Language, device, progress)
	}
	if s.diagnostics != nil {
		// Only an explicit diagnostic launch saves the exact ASR input. Neither
		// the ordinary log nor the default playback path records speech or URLs.
		if err := s.diagnostics.record(chunk, reply, timing); err != nil {
			log.Print("aisub: 无法写入本地字幕诊断，后续诊断记录已停止")
		}
	}
	return chunkResult{chunk: chunk, reply: reply, audioOK: true, eof: isEOF}
}

func playbackClockDiagnostics(audio subtitleAudio) media.SubtitlePlaybackTimelineDiagnostics {
	if provider, ok := audio.(interface {
		PlaybackTimelineDiagnostics() media.SubtitlePlaybackTimelineDiagnostics
	}); ok {
		return provider.PlaybackTimelineDiagnostics()
	}
	return media.SubtitlePlaybackTimelineDiagnostics{Mode: "legacy", Reason: "no_playback_timeline"}
}

// The read owner probes the provider outside the session lock. A reader can
// downgrade once; neither Snapshot nor a later native playlist may re-enable
// a clock whose correspondence has already been lost for this audio reader.
func (s *subtitleSession) refreshPlaybackTimeline(audio subtitleAudio) bool {
	provider, ok := audio.(interface{ PlaybackTimeline() bool })
	if !s.live || !ok || provider.PlaybackTimeline() {
		return false
	}
	s.mu.Lock()
	changed := s.playbackTimed
	if changed {
		s.playbackTimed = false
		s.liveSeek = false
		s.liveClock = liveCueClock{}
		s.store.Reset()
		s.chunkWarn = ""
		s.syncDetailLocked()
	}
	s.mu.Unlock()
	if changed {
		clock := playbackClockDiagnostics(audio)
		log.Printf("aisub: live clock mode=%s reason=%s segments=%d", clock.Mode, clock.Reason, clock.SegmentCount)
		s.notify()
	}
	return changed
}

func isPermanentASRError(err error, everSucceeded bool) bool {
	if err == nil {
		return false
	}
	var status endpointStatus
	if errors.As(err, &status) {
		code := int(status)
		return code != http.StatusRequestTimeout && code != http.StatusTooManyRequests && code < 500
	}
	if !everSucceeded && errors.Is(err, errEndpointJSON) {
		return true
	}
	return strings.Contains(err.Error(), "接口地址无效")
}

func sleepContext(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func (s *subtitleSession) translate(t translator, jobs <-chan translationJob) {
	if t.cfg.workers != nil {
		defer t.cfg.workers.translation.close()
	}
	for job := range jobs {
		if s.ctx.Err() != nil {
			return
		}
		started := time.Now()
		var queueWait time.Duration
		if !job.queuedAt.IsZero() {
			queueWait = started.Sub(job.queuedAt)
		}
		var firstReady time.Duration
		var completed int
		publish := func(i int, value string) {
			cue := job.cues[i]
			s.mu.Lock()
			if s.ctx.Err() != nil {
				s.mu.Unlock()
				return
			}
			completed++
			if completed == 1 {
				firstReady = time.Since(started)
			}
			changed := s.store.SetTranslation(cue.Start, cue.Text, value)
			s.mu.Unlock()
			if changed {
				s.notify()
			}
		}
		var changed bool
		var err error
		if t.cfg.TranslateMode == TranslateLocal {
			_, err = t.translateProgress(s.ctx, job.cues, job.preceding, job.detected, publish)
		} else {
			var values []string
			values, err = t.translate(s.ctx, job.cues, job.preceding, job.detected)
			if s.ctx.Err() != nil {
				return
			}
			for i, value := range values {
				cue := job.cues[i]
				changed = s.store.SetTranslation(cue.Start, cue.Text, value) || changed
			}
		}
		if s.ctx.Err() != nil {
			return
		}
		if t.cfg.TranslateMode == TranslateLocal {
			backend, gpuFallback := "not_used", false
			if completed > 0 {
				backend = "CPU command"
				if t.cfg.workers != nil {
					backend = t.cfg.workers.translation.device
					gpuFallback = t.cfg.workers.translation.gpuFailed
				}
			}
			result := "ok"
			if err != nil {
				result = "error"
			}
			log.Printf("aisub: local translation model=%s input_lines=%d completed_lines=%d queue_wait=%s first_ready=%s total=%s pending_jobs=%d backend=%q gpu_fallback=%t keep_loaded=%t result=%s",
				t.cfg.LocalModel(true).ID, len(job.cues), completed, queueWait.Round(time.Millisecond), firstReady.Round(time.Millisecond), time.Since(started).Round(time.Millisecond), len(jobs), backend, gpuFallback, t.cfg.KeepLoaded, result)
		}
		s.mu.Lock()
		if s.status.Kind == StatusRunning {
			s.transWarn = t.cfg.localTranslationWarning()
			if err != nil {
				s.transWarn = "字幕翻译暂不可用，请检查翻译服务设置"
				if t.cfg.TranslateMode == TranslateLocal {
					s.transWarn = err.Error()
				}
			}
			changed = s.syncDetailLocked() || changed
		}
		s.mu.Unlock()
		if changed {
			s.notify()
		}
	}
}

func uncovered(ranges []timeRange, start, end time.Duration) (time.Duration, time.Duration) {
	for _, r := range ranges {
		if r.start > start {
			return start, min(end, r.start)
		}
		start = max(start, r.end)
		if start >= end {
			break
		}
	}
	return start, end
}

func addCoverage(ranges []timeRange, next timeRange) []timeRange {
	if next.end <= next.start {
		return ranges
	}
	first := 0
	for first < len(ranges) && ranges[first].end < next.start {
		first++
	}
	last := first
	for last < len(ranges) && ranges[last].start <= next.end {
		next.start = min(next.start, ranges[last].start)
		next.end = max(next.end, ranges[last].end)
		last++
	}
	return slices.Replace(ranges, first, last, next)
}

func cutAtPause(chunk *media.SubtitlePCM) {
	const frame = media.SubtitleSampleRate / 10
	for end := (len(chunk.Samples) - frame) / frame * frame; end >= 8*media.SubtitleSampleRate; end -= frame {
		if rms(chunk.Samples[end-frame:end+frame]) < 0.006 {
			chunk.Samples = chunk.Samples[:end]
			chunk.End = chunk.Start + time.Duration(end)*time.Second/media.SubtitleSampleRate
			return
		}
	}
}
