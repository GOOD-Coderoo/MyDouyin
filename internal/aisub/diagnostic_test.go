package aisub

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"douyin/internal/media"
)

func newTestSessionDiagnostics(t *testing.T, src StreamSource) *sessionDiagnostics {
	t.Helper()
	t.Setenv(sessionDiagnosticEnv, filepath.Join(t.TempDir(), "capture"))
	d := newSessionDiagnostics(src)
	if d == nil {
		t.Fatal("absolute diagnostic directory was not enabled")
	}
	return d
}

func readDiagnosticRecord(t *testing.T, d *sessionDiagnostics, name string) (diagnosticRecord, []byte, []byte) {
	t.Helper()
	root := filepath.Join(d.dir, name)
	raw, err := os.ReadFile(filepath.Join(root, "metadata.json"))
	if err != nil {
		t.Fatal(err)
	}
	var record diagnosticRecord
	if err := json.Unmarshal(raw, &record); err != nil {
		t.Fatal(err)
	}
	wav, err := os.ReadFile(filepath.Join(root, "audio.wav"))
	if err != nil {
		t.Fatal(err)
	}
	return record, raw, wav
}

func TestSessionDiagnosticsDisabledByDefault(t *testing.T) {
	t.Setenv(sessionDiagnosticEnv, "")
	d := newSessionDiagnostics(StreamSource{Live: true})
	if d != nil {
		t.Fatal("diagnostics enabled without explicit environment variable")
	}
	if err := d.record(media.SubtitlePCM{Samples: []int16{1, -1}}, transcription{}, diagnosticTiming{}); err != nil {
		t.Fatal(err)
	}
}

func TestSessionDiagnosticsRejectsRelativeDirectory(t *testing.T) {
	t.Setenv(sessionDiagnosticEnv, "relative-aisub-diagnostics")
	if newSessionDiagnostics(StreamSource{}) != nil {
		t.Fatal("relative diagnostic directory accepted")
	}
}

func TestSessionDiagnosticsCopiesExactPCMAndTiming(t *testing.T) {
	d := newTestSessionDiagnostics(t, StreamSource{Key: "room", URL: "https://example.test/stream", Live: true})
	pcm := []int16{-32768, -1, 0, 1, 32767}
	original := append([]int16(nil), pcm...)
	chunk := media.SubtitlePCM{Start: 7 * time.Second, End: 11 * time.Second, Samples: pcm}
	reply := transcription{Text: "spoken words", Language: "en", Segments: []transcriptionSegment{{Start: 0.2, End: 0.8, Text: "spoken words", NoSpeech: 0.1}}}
	start := time.Date(2026, 12, 30, 22, 30, 44, 123456789, time.FixedZone("test", 8*60*60))
	timing := diagnosticTiming{ReadStarted: start, ReadFinished: start.Add(6 * time.Second), RecognizedAt: start.Add(6500 * time.Millisecond), PlayheadBefore: 7 * time.Second, PlayheadAfter: 13 * time.Second}
	if err := d.record(chunk, reply, timing); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(pcm, original) {
		t.Fatal("diagnostic write modified recognizer input")
	}
	// The stored data cannot retain aliases into buffers reused by the decoder.
	pcm[0] = 777
	reply.Segments[0].Text = "replacement"
	r, _, wav := readDiagnosticRecord(t, d, "chunk-001")
	if len(wav) != 44+2*len(original) || string(wav[:4]) != "RIFF" || string(wav[8:16]) != "WAVEfmt " || string(wav[36:40]) != "data" {
		t.Fatalf("incorrect WAV header or size: %d bytes", len(wav))
	}
	if binary.LittleEndian.Uint16(wav[20:22]) != 1 || binary.LittleEndian.Uint16(wav[22:24]) != 1 || binary.LittleEndian.Uint32(wav[24:28]) != media.SubtitleSampleRate || binary.LittleEndian.Uint16(wav[34:36]) != 16 {
		t.Fatal("diagnostic WAV is not 16 kHz signed 16-bit mono PCM")
	}
	if binary.LittleEndian.Uint32(wav[4:8]) != uint32(len(wav)-8) || binary.LittleEndian.Uint32(wav[40:44]) != uint32(2*len(original)) {
		t.Fatal("incorrect WAV chunk lengths")
	}
	var decoded = make([]int16, len(original))
	if err := binary.Read(bytes.NewReader(wav[44:]), binary.LittleEndian, decoded); err != nil || !reflect.DeepEqual(decoded, original) {
		t.Fatalf("saved samples = %v, error=%v", decoded, err)
	}
	if r.Version != 1 || r.Index != 1 || !r.Live || r.WAVFile != "audio.wav" || r.SampleCount != len(original) || r.PCMDuration != time.Duration(len(original))*time.Second/media.SubtitleSampleRate || r.ChunkStart != chunk.Start || r.ChunkEnd != chunk.End || r.RMS != rms(original) {
		t.Fatalf("metadata does not describe exact input: %+v", r)
	}
	if !r.Timing.ReadStarted.Equal(timing.ReadStarted) || !r.Timing.ReadFinished.Equal(timing.ReadFinished) || !r.Timing.RecognizedAt.Equal(timing.RecognizedAt) || r.Timing.PlayheadBefore != timing.PlayheadBefore || r.Timing.PlayheadAfter != timing.PlayheadAfter {
		t.Fatalf("recorded timing differs: %+v", r.Timing)
	}
	if r.Transcription.Text != "spoken words" || r.Transcription.Language != "en" || len(r.Transcription.Segments) != 1 || r.Transcription.Segments[0].Text != "spoken words" || r.Transcription.Segments[0].Start != 0.2 || r.Transcription.Segments[0].NoSpeech != 0.1 {
		t.Fatalf("response was not preserved: %+v", r.Transcription)
	}
}

func TestSessionDiagnosticsKeepsSourceSecretsOut(t *testing.T) {
	src := StreamSource{
		Key: "private-source-key", URL: "https://private.example/stream.m3u8?token=signature-secret",
		Headers: map[string]string{"Authorization": "Bearer header-secret"}, DecryptKey: []byte("decryption-secret"), Live: true,
	}
	d := newTestSessionDiagnostics(t, src)
	if err := d.record(media.SubtitlePCM{Samples: []int16{100, -100}}, transcription{Text: "hello"}, diagnosticTiming{}); err != nil {
		t.Fatal(err)
	}
	r, raw, _ := readDiagnosticRecord(t, d, "chunk-001")
	if len(r.SourceSHA256) != 64 || strings.Trim(r.SourceSHA256, "0123456789abcdef") != "" {
		t.Fatalf("source identifier is not SHA256: %q", r.SourceSHA256)
	}
	for _, secret := range []string{src.Key, src.URL, "private.example", "signature-secret", "header-secret", "decryption-secret", "Authorization"} {
		if strings.Contains(string(raw), secret) || strings.Contains(d.dir, secret) {
			t.Fatalf("diagnostics exposed %q", secret)
		}
	}
	second := newSessionDiagnostics(src)
	if second == nil || second.dir == d.dir || second.sourceSHA256 != d.sourceSHA256 {
		t.Fatal("sessions must have distinct folders and stable hashed identities")
	}
}

func TestSessionDiagnosticsRecordQuota(t *testing.T) {
	d := newTestSessionDiagnostics(t, StreamSource{})
	for range sessionDiagnosticMaxRecords + 4 {
		if err := d.record(media.SubtitlePCM{Samples: []int16{1, -1}}, transcription{}, diagnosticTiming{}); err != nil {
			t.Fatal(err)
		}
	}
	entries, err := os.ReadDir(d.dir)
	if err != nil || len(entries) != sessionDiagnosticMaxRecords || d.records != sessionDiagnosticMaxRecords || !d.stopped {
		t.Fatalf("record quota not enforced: files=%d records=%d stopped=%v error=%v", len(entries), d.records, d.stopped, err)
	}
}

func TestSessionDiagnosticsSampleQuota(t *testing.T) {
	d := newTestSessionDiagnostics(t, StreamSource{})
	chunk := media.SubtitlePCM{Samples: make([]int16, 15*media.SubtitleSampleRate)}
	for range 6 {
		if err := d.record(chunk, transcription{}, diagnosticTiming{}); err != nil {
			t.Fatal(err)
		}
	}
	if d.records != 4 || d.samples != sessionDiagnosticMaxSamples || !d.stopped {
		t.Fatalf("60 second quota not enforced: records=%d samples=%d stopped=%v", d.records, d.samples, d.stopped)
	}
	entries, err := os.ReadDir(d.dir)
	if err != nil || len(entries) != 4 {
		t.Fatalf("extra files after sample quota: %d, %v", len(entries), err)
	}
}

func TestSessionDiagnosticsNeverTruncatesInputAtQuota(t *testing.T) {
	d := newTestSessionDiagnostics(t, StreamSource{})
	for _, count := range []int{59 * media.SubtitleSampleRate, 2 * media.SubtitleSampleRate, 1} {
		if err := d.record(media.SubtitlePCM{Samples: make([]int16, count)}, transcription{}, diagnosticTiming{}); err != nil {
			t.Fatal(err)
		}
	}
	entries, err := os.ReadDir(d.dir)
	if err != nil || len(entries) != 1 || d.records != 1 || d.samples != 59*media.SubtitleSampleRate || !d.stopped {
		t.Fatalf("a partial or later chunk was admitted after quota: %d, %+v, %v", len(entries), d, err)
	}
	r, _, wav := readDiagnosticRecord(t, d, "chunk-001")
	if r.SampleCount != 59*media.SubtitleSampleRate || len(wav) != 44+2*r.SampleCount {
		t.Fatal("diagnostic input was truncated")
	}
}

func TestSessionDiagnosticsWriteFailureStopsWithoutLeakingPath(t *testing.T) {
	d := newTestSessionDiagnostics(t, StreamSource{})
	blocked := filepath.Join(t.TempDir(), "private-invalid-directory")
	if err := os.WriteFile(blocked, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	d.dir = blocked
	chunk := media.SubtitlePCM{Samples: []int16{1, -1}}
	err := d.record(chunk, transcription{}, diagnosticTiming{})
	if err != errSessionDiagnosticWrite || strings.Contains(err.Error(), blocked) || !d.stopped || d.records != 0 || d.samples != 0 {
		t.Fatalf("write failure was not sanitized: %v", err)
	}
	if err := d.record(chunk, transcription{}, diagnosticTiming{}); err != nil {
		t.Fatalf("disabled writer retried after failure: %v", err)
	}
	content, err := os.ReadFile(blocked)
	if err != nil || string(content) != "keep" {
		t.Fatal("failed write damaged existing path")
	}
}

func TestSessionDiagnosticsRejectsUnavailableDirectory(t *testing.T) {
	blocked := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocked, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(sessionDiagnosticEnv, filepath.Join(blocked, "child"))
	if newSessionDiagnostics(StreamSource{}) != nil {
		t.Fatal("invalid diagnostic directory accepted")
	}
}

func TestSessionDiagnosticsInvalidResponseDoesNotPublishPartialFiles(t *testing.T) {
	d := newTestSessionDiagnostics(t, StreamSource{})
	if err := d.record(media.SubtitlePCM{Samples: []int16{1}}, transcription{Segments: []transcriptionSegment{{Start: math.NaN()}}}, diagnosticTiming{}); err != errSessionDiagnosticWrite {
		t.Fatalf("invalid response error = %v", err)
	}
	entries, err := os.ReadDir(d.dir)
	if err != nil || len(entries) != 0 || !d.stopped {
		t.Fatalf("partial record published: files=%d, stopped=%v, error=%v", len(entries), d.stopped, err)
	}
}

func TestSessionDiagnosticsConcurrentQuota(t *testing.T) {
	d := newTestSessionDiagnostics(t, StreamSource{})
	var workers sync.WaitGroup
	errors := make(chan error, 64)
	for range 64 {
		workers.Go(func() {
			if err := d.record(media.SubtitlePCM{Samples: []int16{1, -1}}, transcription{}, diagnosticTiming{}); err != nil {
				errors <- err
			}
		})
	}
	workers.Wait()
	close(errors)
	for err := range errors {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(d.dir)
	if err != nil || len(entries) != sessionDiagnosticMaxRecords || d.records != sessionDiagnosticMaxRecords {
		t.Fatalf("concurrent writes escaped record quota: %d, %d, %v", len(entries), d.records, err)
	}
}
