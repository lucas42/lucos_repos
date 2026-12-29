package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"lucos_repos/conventions"
)

func post(handler http.HandlerFunc, path string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	handler(w, httptest.NewRequest("POST", path, nil))
	return w
}

func TestSweepTrigger_Gap(t *testing.T) {
	runs := 0
	running := false
	handler := newSweepTriggerHandler(func() bool { runs++; return true }, func() bool { return running }, time.Hour)

	if code := post(handler, "/api/sweep").Code; code != http.StatusAccepted {
		t.Fatalf("expected 202, got %d", code)
	}
	w := post(handler, "/api/sweep")
	if w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") != "3600" {
		t.Errorf("expected 429 with Retry-After, got %d %q", w.Code, w.Header().Get("Retry-After"))
	}
	if runs != 1 {
		t.Errorf("expected one run, got %d", runs)
	}
}

func TestRerunLimiter_Gaps(t *testing.T) {
	l := &rerunLimiter{}
	now := time.Now()

	if running, wait := l.begin(rerunConvention, now); running || wait > 0 {
		t.Fatal("first rerun should be allowed")
	}
	if running, _ := l.begin(rerunOne, now); !running {
		t.Error("a second rerun shouldn't run alongside the first")
	}
	l.finish(rerunConvention, now)

	if _, wait := l.begin(rerunOne, now.Add(9*time.Second)); wait != time.Second {
		t.Errorf("expected to wait 1s, got %s", wait)
	}
	later := now.Add(10 * time.Second)
	if _, wait := l.begin(rerunConvention, later); wait != 5*time.Minute-10*time.Second {
		t.Errorf("expected the longer gap for another convention-only rerun, got %s", wait)
	}
	if running, wait := l.begin(rerunRepo, later); running || wait > 0 {
		t.Fatal("a repo rerun should be allowed after the short gap")
	}
	l.finish(rerunRepo, later)
	if _, wait := l.begin(rerunRepo, later.Add(10*time.Second)); wait != 50*time.Second {
		t.Errorf("expected a minute between repo reruns, got %s", wait)
	}
}

func TestRerunLimiter_HourlyMaximum(t *testing.T) {
	l := &rerunLimiter{}
	start := time.Now()
	for i := range rerunsInHour {
		now := start.Add(time.Duration(i) * 20 * time.Second)
		if running, wait := l.begin(rerunOne, now); running || wait > 0 {
			t.Fatalf("rerun %d should be allowed", i)
		}
		l.finish(rerunOne, now)
	}
	if _, wait := l.begin(rerunOne, start.Add(30*time.Minute)); wait != 30*time.Minute {
		t.Errorf("expected to wait until the oldest is an hour old, got %s", wait)
	}
	if running, wait := l.begin(rerunOne, start.Add(time.Hour)); running || wait > 0 {
		t.Error("should be allowed again an hour after the first")
	}
}

func TestRerunHandler_RefusesRepeat(t *testing.T) {
	db := openTestDB(t)
	db.UpsertRepo("lucas42/test_repo", "system", false)
	db.UpsertConvention("allow-auto-merge", "Allow auto-merge")
	db.SaveFinding(conventions.ConventionResult{Convention: "allow-auto-merge"}, "lucas42/test_repo", "")
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer github.Close()
	handler := newRerunHandler(db, fakeGitHubAuth(t), github.URL, github.URL)
	path := "/api/rerun?repo=lucas42/test_repo&convention=allow-auto-merge"

	if code := post(handler, path).Code; code != http.StatusOK {
		t.Fatalf("expected 200, got %d", code)
	}
	if code := post(handler, path).Code; code != http.StatusTooManyRequests {
		t.Errorf("expected 429 for an immediate repeat, got %d", code)
	}
}
