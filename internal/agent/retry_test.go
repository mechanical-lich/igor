package agent

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/mechanical-lich/igor/internal/llm"
)

// waits replaces the pauses between attempts and records how long they were.
func waits(t *testing.T) *[]time.Duration {
	oldPause, oldDelay := pause, retryDelay
	t.Cleanup(func() { pause, retryDelay = oldPause, oldDelay })
	retryDelay = time.Second
	var got []time.Duration
	pause = func(_ context.Context, wait time.Duration) error {
		got = append(got, wait)
		return nil
	}
	return &got
}

func TestWaitingBetweenAttempts(t *testing.T) {
	for name, c := range map[string]struct {
		failure  llm.StatusError
		min, max time.Duration // of the first wait
		notice   string
	}{
		"as long as the server asks": {llm.StatusError{Code: 429, Detail: "slow down", RetryAfter: 20 * time.Second}, 20 * time.Second, 20 * time.Second,
			"rate limited by the model server, trying again in 20s: model returned status 429: slow down"},
		"as long as is allowed": {llm.StatusError{Code: 429, RetryAfter: time.Minute}, time.Minute, time.Minute, "trying again in 1m0s"},
		"overloaded": {llm.StatusError{Code: 503, RetryAfter: 3 * time.Second}, 3 * time.Second, 3 * time.Second,
			"the model server failed and asked for a wait, trying again in 3s: "},
		"rate limited without a time": {llm.StatusError{Code: 429}, 5 * time.Second, 7500 * time.Millisecond, "rate limited by the model server, trying again in "},
		"any other failure":           {llm.StatusError{Code: 500}, time.Second, 1500 * time.Millisecond, "the model server failed, trying again: "},
	} {
		got := waits(t)
		again := c.failure
		model := &flakyModel{failures: []error{&c.failure, &again}}
		model.replies = []llm.Message{say("done")}
		ag, _ := setup(t, model, nil)
		rec := &memoryRecorder{}
		ag.SetRecorder(rec)
		var notices []string
		ag.observer.Retrying = func(_ int, _ time.Duration, notice string) { notices = append(notices, notice) }
		if answer, err := ag.Send(context.Background(), "go"); err != nil || answer != "done" {
			t.Errorf("%s: %q, %v", name, answer, err)
			continue
		}
		if len(*got) != 2 || (*got)[0] < c.min || (*got)[0] > c.max {
			t.Errorf("%s: waited %v, want from %v to %v", name, *got, c.min, c.max)
		}
		if c.failure.RetryAfter == 0 && (*got)[1] < 2*c.min {
			t.Errorf("%s: the second wait should be longer: %v", name, *got)
		}
		if len(notices) != 2 || !strings.HasPrefix(notices[0], c.notice) && !strings.Contains(notices[0], c.notice) {
			t.Errorf("%s: notices %q", name, notices)
		}
		logged := 0
		for _, e := range rec.events {
			if e["event"] == "retry" {
				if e["notice"] != notices[logged] || e["wait_seconds"] != (*got)[logged].Seconds() {
					t.Errorf("%s: logged %v", name, e)
				}
				logged++
			}
		}
		if logged != 2 {
			t.Errorf("%s: logged %d retries", name, logged)
		}
	}
}

func TestWhenNotToTryAgain(t *testing.T) {
	for want, failure := range map[string]*llm.StatusError{
		"no credit": {Code: 402, Detail: "no credit"},
		"hopeless":  {Code: 429, Detail: "hopeless", NoRetry: true},
		"asked for a wait of 5m0s before another attempt, and igor waits 1m0s": {Code: 429, RetryAfter: 5 * time.Minute},
	} {
		got := waits(t)
		model := &flakyModel{failures: []error{failure}}
		model.replies = []llm.Message{say("done")}
		ag, _ := setup(t, model, nil)
		_, err := ag.Send(context.Background(), "go")
		var status *llm.StatusError
		if err == nil || !strings.Contains(err.Error(), want) || !errors.As(err, &status) {
			t.Errorf("want %q, got %v", want, err)
		}
		if model.calls != 1 || len(*got) != 0 {
			t.Errorf("%s: %d requests, waits %v", want, model.calls, *got)
		}
	}
}

func TestCancellingAWait(t *testing.T) {
	model := &flakyModel{failures: []error{&llm.StatusError{Code: 429, RetryAfter: 50 * time.Second}}}
	ag, _ := setup(t, model, nil)
	ctx, cancel := context.WithCancel(context.Background())
	var cancelled time.Time
	ag.observer.Retrying = func(int, time.Duration, string) {
		time.AfterFunc(20*time.Millisecond, func() { cancelled = time.Now(); cancel() })
	}
	_, err := ag.Send(ctx, "go")
	if took := time.Since(cancelled); !errors.Is(err, context.Canceled) || took > 2*time.Second || model.calls != 1 {
		t.Errorf("%v after %v and %d requests", err, took, model.calls)
	}
}
