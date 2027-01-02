package aisub

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestLocalTranslationSequencePublishesBeforeNextInference(t *testing.T) {
	var events []string
	got, err := translateLocalSequence(t.Context(), []string{"first", "second"}, func(_ context.Context, line string) (string, error) {
		events = append(events, "infer:"+line)
		return " translated:" + line + " ", nil
	}, func(i int, text string) {
		events = append(events, "publish:"+text)
	})
	if err != nil || !slices.Equal(got, []string{"translated:first", "translated:second"}) {
		t.Fatalf("sequence=%q err=%v", got, err)
	}
	want := []string{"infer:first", "publish:translated:first", "infer:second", "publish:translated:second"}
	if !slices.Equal(events, want) {
		t.Fatalf("completed first line waited for a later inference: %q", events)
	}
}

func TestLocalTranslationProgressPreservesPartialResultAndTargetIndexes(t *testing.T) {
	failure := errors.New("second line failed")
	tr := translator{cfg: Config{TranslateMode: TranslateLocal, TargetLang: "zh-CN"}, localProgress: func(ctx context.Context, _ Config, lines []string, publish func(int, string)) ([]string, error) {
		if !slices.Equal(lines, []string{"first", "second"}) {
			t.Fatalf("target-language filtering changed: %q", lines)
		}
		return translateLocalSequence(ctx, lines, func(_ context.Context, line string) (string, error) {
			if line == "second" {
				return "", failure
			}
			return "第一句", nil
		}, publish)
	}}
	var indexes []int
	got, err := tr.translateProgress(t.Context(), []Cue{{Text: "原文已是中文"}, {Text: "first"}, {Text: "second"}}, nil, "English", func(i int, text string) {
		indexes = append(indexes, i)
		if text != "第一句" {
			t.Fatalf("wrong incremental result: %q", text)
		}
	})
	if !errors.Is(err, failure) || !slices.Equal(got, []string{"", "第一句", ""}) || !slices.Equal(indexes, []int{1}) {
		t.Fatalf("partial result shifted or disappeared: out=%q indexes=%v err=%v", got, indexes, err)
	}
}

func TestLocalTranslationSequenceCancellationDoesNotPublishLateResult(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var published []int
	got, err := translateLocalSequence(ctx, []string{"first", "second"}, func(_ context.Context, line string) (string, error) {
		if line == "second" {
			cancel()
		}
		return line, nil
	}, func(i int, _ string) { published = append(published, i) })
	if !errors.Is(err, context.Canceled) || !slices.Equal(got, []string{"first"}) || !slices.Equal(published, []int{0}) {
		t.Fatalf("cancelled inference leaked a result: out=%q publish=%v err=%v", got, published, err)
	}
}

func TestLocalTranslationSequenceRejectsEmptyResultWithoutHidingFirst(t *testing.T) {
	var published []string
	got, err := translateLocalSequence(t.Context(), []string{"first", "second"}, func(_ context.Context, line string) (string, error) {
		if line == "second" {
			return "  ", nil
		}
		return "第一句", nil
	}, func(_ int, text string) { published = append(published, text) })
	if err == nil || !strings.Contains(err.Error(), "未返回译文") || !slices.Equal(got, []string{"第一句"}) || !slices.Equal(published, got) {
		t.Fatalf("empty tail lost a finished line: out=%q publish=%q err=%v", got, published, err)
	}
}

func TestLocalTranslationProgressSkipsAlreadyTargetWithoutInference(t *testing.T) {
	called := false
	tr := translator{cfg: Config{TranslateMode: TranslateLocal, TargetLang: "zh-CN"}, localProgress: func(context.Context, Config, []string, func(int, string)) ([]string, error) {
		called = true
		return nil, errors.New("unexpected inference")
	}}
	got, err := tr.translateProgress(t.Context(), []Cue{{Text: "已经是中文"}}, nil, "en", func(int, string) { called = true })
	if called || err != nil || !slices.Equal(got, []string{""}) {
		t.Fatalf("unnecessary inference or publication: called=%v out=%q err=%v", called, got, err)
	}
}

func TestLocalTranslationFallbackWarningIsIndependentOfASR(t *testing.T) {
	if !LocalSupported() {
		t.Skip("Windows model runtime")
	}
	t.Setenv("APPDATA", t.TempDir())
	cfg := Config{TranslateMode: TranslateLocal, TranslationModel: "qwen-1.5b", UseGPU: true, workers: &localWorkers{}}
	cfg.workers.speech.gpuFailed = true
	if got := cfg.localTranslationWarning(); got != "" {
		t.Fatalf("speech failure incorrectly reported as translation failure: %q", got)
	}
	cfg.workers.translation.gpuFailed = true
	if got := cfg.localTranslationWarning(); !strings.Contains(got, "翻译 GPU 组件未安装") || !strings.Contains(got, "CPU") {
		t.Fatalf("translation CPU fallback not explained: %q", got)
	}
	cfg.UseGPU = false
	if got := cfg.localTranslationWarning(); got != "" {
		t.Fatalf("intentional CPU selection warned about GPU: %q", got)
	}
	cfg.UseGPU, cfg.TranslateMode = true, TranslateOff
	if got := cfg.localTranslationWarning(); got != "" {
		t.Fatalf("disabled local translation warned: %q", got)
	}
}

func TestSessionLocalTranslationBackfillsWhileLaterLineBlocked(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	cues := []Cue{{Start: time.Second, End: 3 * time.Second, Text: "first"}, {Start: 3 * time.Second, End: 5 * time.Second, Text: "second"}}
	notified := make(chan struct{}, 8)
	s := &subtitleSession{ctx: ctx, cancel: cancel, store: NewCueStore(),
		status: Status{Kind: StatusRunning}, onUpdate: func() { notified <- struct{}{} }}
	s.store.Append(cues...)
	second := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	defer unblock()
	tr := translator{cfg: Config{TranslateMode: TranslateLocal, TargetLang: "zh-CN"}, localProgress: func(ctx context.Context, _ Config, lines []string, publish func(int, string)) ([]string, error) {
		return translateLocalSequence(ctx, lines, func(ctx context.Context, line string) (string, error) {
			if line == "second" {
				close(second)
				select {
				case <-release:
				case <-ctx.Done():
					return "", ctx.Err()
				}
			}
			return "译文:" + line, nil
		}, publish)
	}}
	jobs := make(chan translationJob, 1)
	jobs <- translationJob{cues: cues, detected: "en"}
	close(jobs)
	done := make(chan struct{})
	go func() { defer close(done); s.translate(tr, jobs) }()
	defer func() {
		cancel()
		unblock()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Error("translation loop did not stop")
		}
	}()
	select {
	case <-second:
	case <-time.After(2 * time.Second):
		t.Fatal("second inference never started")
	}
	_, first, ok := s.Snapshot(2 * time.Second)
	if !ok || first.Translated != "译文:first" {
		t.Fatalf("first completed translation remained hidden behind a blocked second line: %+v", first)
	}
	_, later, _ := s.Snapshot(4 * time.Second)
	if later.Translated != "" {
		t.Fatal("unfinished second translation became visible")
	}
	select {
	case <-notified:
	default:
		t.Fatal("first completed translation did not notify the display")
	}
	unblock()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("translation loop did not complete")
	}
	_, later, ok = s.Snapshot(4 * time.Second)
	if !ok || later.Translated != "译文:second" {
		t.Fatalf("second result was not backfilled to its original cue: %+v", later)
	}
}

func TestSessionLocalTranslationCloseDoesNotPublishLateResult(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	cues := []Cue{{Start: 0, End: time.Second, Text: "first"}, {Start: time.Second, End: 2 * time.Second, Text: "second"}}
	notified := make(chan struct{}, 8)
	s := &subtitleSession{ctx: ctx, cancel: cancel, store: NewCueStore(), status: Status{Kind: StatusRunning},
		onUpdate: func() { notified <- struct{}{} }}
	s.store.Append(cues...)
	blocked := make(chan struct{})
	tr := translator{cfg: Config{TranslateMode: TranslateLocal, TargetLang: "zh-CN"}, localProgress: func(ctx context.Context, _ Config, lines []string, publish func(int, string)) ([]string, error) {
		return translateLocalSequence(ctx, lines, func(ctx context.Context, line string) (string, error) {
			if line == "second" {
				close(blocked)
				<-ctx.Done()
				// A backend may return a value as cancellation arrives. It must
				// not reach the store or notify a closed session.
			}
			return "译文:" + line, nil
		}, publish)
	}}
	jobs := make(chan translationJob, 1)
	jobs <- translationJob{cues: cues, detected: "en"}
	close(jobs)
	done := make(chan struct{})
	go func() { defer close(done); s.translate(tr, jobs) }()
	select {
	case <-blocked:
	case <-time.After(2 * time.Second):
		t.Fatal("later inference was not reached")
	}
	s.Close()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("closing the session did not cancel pending translation")
	}
	stored := s.Cues()
	if len(stored) != 2 || stored[0].Translated != "译文:first" || stored[1].Translated != "" || len(notified) != 1 {
		t.Fatalf("closing hid a finished line or published a late result: cues=%+v updates=%d", stored, len(notified))
	}
}

func TestRemoteTranslationProgressRetainsBatchResponseBoundary(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"[\"第一句\",\"第二句\"]"}}]}`))
	}))
	defer server.Close()
	defer unblock()
	tr := translator{cfg: Config{TranslateMode: TranslateLLM, TargetLang: "zh-CN", LLMBaseURL: server.URL, LLMModel: "fixture"}.Normalized(), http: server.Client()}
	published := make(chan int, 2)
	type result struct {
		values []string
		err    error
	}
	done := make(chan result, 1)
	go func() {
		values, err := tr.translateProgress(t.Context(), []Cue{{Text: "first"}, {Text: "second"}}, nil, "en", func(i int, _ string) { published <- i })
		done <- result{values, err}
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("remote batch was not requested")
	}
	if len(published) != 0 {
		t.Fatal("remote result published before the batch response")
	}
	unblock()
	select {
	case got := <-done:
		if got.err != nil || !slices.Equal(got.values, []string{"第一句", "第二句"}) || len(published) != 2 || <-published != 0 || <-published != 1 {
			t.Fatalf("remote batch mapping changed: values=%q err=%v", got.values, got.err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("remote batch did not finish")
	}
}

func TestRemoteTranslationKeepsPartialReturnWhenFallbackCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch calls.Add(1) {
		case 1:
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"not an aligned translation array"}}]}`))
		case 2:
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"[\"第一句\"]"}}]}`))
		default:
			cancel()
		}
	}))
	defer server.Close()
	tr := translator{cfg: Config{TranslateMode: TranslateLLM, TargetLang: "zh-CN", LLMBaseURL: server.URL, LLMModel: "fixture"}.Normalized(), http: server.Client()}
	var notifications int
	values, err := tr.translateProgress(ctx, []Cue{{Text: "first"}, {Text: "second"}}, nil, "en", func(int, string) { notifications++ })
	if err != nil || !slices.Equal(values, []string{"第一句", ""}) || notifications != 0 || calls.Load() != 3 {
		t.Fatalf("cancelled batch lost an already resolved prefix or published after cancel: values=%q err=%v notifications=%d calls=%d", values, err, notifications, calls.Load())
	}
}
