package aisub

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"douyin/internal/media"
)

const (
	sessionDiagnosticEnv        = "MYDOUYIN_AISUB_DIAGNOSTIC_DIR"
	sessionDiagnosticMaxSamples = 60 * media.SubtitleSampleRate
	sessionDiagnosticMaxRecords = 20
)

var errSessionDiagnosticWrite = errors.New("AI 字幕诊断写入失败，诊断记录已停止")

// diagnosticTiming is sampled around the audio read and recognition, not when
// the diagnostic files are written. Playback values remain in the player's
// clock; they must not be mistaken for a verified source-PTS mapping.
type diagnosticTiming struct {
	ReadStarted      time.Time                                 `json:"read_started"`
	ReadFinished     time.Time                                 `json:"read_finished"`
	RecognizedAt     time.Time                                 `json:"recognized_at"`
	PlaybackTimeline bool                                      `json:"playback_timeline"`
	PlayheadBefore   time.Duration                             `json:"playhead_before_ns"`
	PlayheadAfter    time.Duration                             `json:"playhead_after_ns"`
	PlaybackClock    media.SubtitlePlaybackTimelineDiagnostics `json:"playback_clock"`
}

type diagnosticRecord struct {
	Version       int              `json:"version"`
	Index         int              `json:"index"`
	SourceSHA256  string           `json:"source_sha256"`
	Live          bool             `json:"live"`
	WAVFile       string           `json:"wav_file"`
	SampleRate    int              `json:"sample_rate"`
	Channels      int              `json:"channels"`
	PCMFormat     string           `json:"pcm_format"`
	SampleCount   int              `json:"sample_count"`
	PCMDuration   time.Duration    `json:"pcm_duration_ns"`
	ChunkStart    time.Duration    `json:"chunk_start_ns"`
	ChunkEnd      time.Duration    `json:"chunk_end_ns"`
	RMS           float64          `json:"rms"`
	SpeechEnergy  bool             `json:"speech_energy"`
	Timing        diagnosticTiming `json:"timing"`
	Transcription transcription    `json:"transcription"`
}

// sessionDiagnostics is opt-in and bounded. It never holds files open between
// records and does not need a background worker or a Close call.
type sessionDiagnostics struct {
	mu           sync.Mutex
	dir          string
	sourceSHA256 string
	live         bool
	records      int
	samples      int
	stopped      bool
}

func newSessionDiagnostics(src StreamSource) *sessionDiagnostics {
	root := strings.TrimSpace(os.Getenv(sessionDiagnosticEnv))
	if root == "" {
		return nil
	}
	// Never turn a relative setting into a surprise recording directory in the
	// working tree or the installed application's directory.
	if !filepath.IsAbs(root) {
		log.Print("AI 字幕诊断目录须为绝对路径，诊断记录未开启")
		return nil
	}
	root = filepath.Clean(root)
	if err := os.MkdirAll(root, 0o700); err != nil {
		log.Print("AI 字幕诊断目录不可用，诊断记录未开启")
		return nil
	}
	dir, err := os.MkdirTemp(root, "session-")
	if err != nil {
		log.Print("AI 字幕诊断目录不可用，诊断记录未开启")
		return nil
	}
	// Keep only a one-way identifier. URLs, source keys, request headers and
	// decryption credentials must never be included in diagnostic metadata.
	id := sha256.Sum256([]byte(src.Key + "\x00" + src.URL))
	return &sessionDiagnostics{dir: dir, sourceSHA256: hex.EncodeToString(id[:]), live: src.Live}
}

// record writes a complete, private copy of the PCM supplied to recognition and
// its response. A chunk that would exceed the quota is omitted, not truncated:
// a shortened recording could otherwise be mistaken for the full ASR input.
// Errors disable further writes and contain no paths, media URLs or secrets.
func (d *sessionDiagnostics) record(chunk media.SubtitlePCM, reply transcription, timing diagnosticTiming) error {
	if d == nil {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.stopped || len(chunk.Samples) == 0 {
		return nil
	}
	if d.records >= sessionDiagnosticMaxRecords || len(chunk.Samples) > sessionDiagnosticMaxSamples-d.samples {
		d.stopped = true
		return nil
	}
	pcm := slices.Clone(chunk.Samples)
	reply.Segments = slices.Clone(reply.Segments)
	record := diagnosticRecord{
		Version: 1, Index: d.records + 1, SourceSHA256: d.sourceSHA256, Live: d.live,
		WAVFile: "audio.wav", SampleRate: media.SubtitleSampleRate, Channels: 1, PCMFormat: "pcm_s16le",
		SampleCount: len(pcm), PCMDuration: time.Duration(len(pcm)) * time.Second / media.SubtitleSampleRate,
		ChunkStart: chunk.Start, ChunkEnd: chunk.End, RMS: rms(pcm), SpeechEnergy: hasSpeechEnergy(pcm),
		Timing: timing, Transcription: reply,
	}
	metadata, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		d.stopped = true
		return errSessionDiagnosticWrite
	}
	var wav bytes.Buffer
	writeWAV(&wav, pcm)
	// Publish the WAV and metadata together. Only this function's freshly
	// created temporary directory is removed on failure; never the user's root.
	pending, err := os.MkdirTemp(d.dir, ".pending-")
	if err != nil {
		d.stopped = true
		return errSessionDiagnosticWrite
	}
	defer func() { _ = os.RemoveAll(pending) }()
	if err = os.WriteFile(filepath.Join(pending, "audio.wav"), wav.Bytes(), 0o600); err == nil {
		err = os.WriteFile(filepath.Join(pending, "metadata.json"), append(metadata, '\n'), 0o600)
	}
	if err == nil {
		err = os.Rename(pending, filepath.Join(d.dir, fmt.Sprintf("chunk-%03d", d.records+1)))
	}
	if err != nil {
		d.stopped = true
		return errSessionDiagnosticWrite
	}
	d.records++
	d.samples += len(pcm)
	if d.records == sessionDiagnosticMaxRecords || d.samples == sessionDiagnosticMaxSamples {
		d.stopped = true
	}
	return nil
}
