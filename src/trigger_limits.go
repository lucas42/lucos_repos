package main

import (
	"math"
	"net/http"
	"strconv"
	"sync"
	"time"
)

// Limits on manually triggered runs, so that repeated calls can't use up the
// GitHub API rate limit.
const (
	sweepGap     = time.Hour
	prSweepGap   = 5 * time.Minute
	rerunsInHour = 30
)

// rerunKind is what a rerun covers, which decides how soon the next of that
// kind may start.
type rerunKind int

const (
	rerunOne        rerunKind = iota // one convention for one repo
	rerunRepo                        // every convention for one repo
	rerunConvention                  // one convention for every repo
)

// rerunGaps: any rerun is followed by the rerunOne gap; the longer gaps apply
// between reruns of the same kind.
var rerunGaps = map[rerunKind]time.Duration{
	rerunOne:        10 * time.Second,
	rerunRepo:       time.Minute,
	rerunConvention: 5 * time.Minute,
}

func tooSoon(w http.ResponseWriter, wait time.Duration) {
	w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(wait.Seconds()))))
	http.Error(w, "triggered too recently, try again later", http.StatusTooManyRequests)
}

// newSweepTriggerHandler starts a background sweep: 409 if one is running, 429
// if the last manual trigger was less than gap ago.
func newSweepTriggerHandler(trigger, inProgress func() bool, gap time.Duration) http.HandlerFunc {
	var mu sync.Mutex
	var next time.Time
	return func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if wait := time.Until(next); wait > 0 && !inProgress() {
			tooSoon(w, wait)
			return
		}
		if !trigger() {
			http.Error(w, "sweep already in progress", http.StatusConflict)
			return
		}
		next = time.Now().Add(gap)
		w.WriteHeader(http.StatusAccepted)
	}
}

// rerunLimiter allows one rerun at a time, with a gap after each and a maximum
// number in any hour.
type rerunLimiter struct {
	mu       sync.Mutex
	running  bool
	next     time.Time
	nextKind map[rerunKind]time.Time
	recent   []time.Time // start times within the last hour, oldest first
}

// begin claims the limiter.  It returns running=true if a rerun is in progress,
// or a positive wait if it's too soon.  Otherwise the caller must call finish.
func (l *rerunLimiter) begin(kind rerunKind, now time.Time) (running bool, wait time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.running {
		return true, 0
	}
	for len(l.recent) > 0 && now.Sub(l.recent[0]) >= time.Hour {
		l.recent = l.recent[1:]
	}
	wait = max(l.next.Sub(now), l.nextKind[kind].Sub(now))
	if len(l.recent) >= rerunsInHour {
		wait = max(wait, l.recent[0].Add(time.Hour).Sub(now))
	}
	if wait > 0 {
		return false, wait
	}
	l.running = true
	l.recent = append(l.recent, now)
	return false, 0
}

func (l *rerunLimiter) finish(kind rerunKind, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.running = false
	l.next = now.Add(rerunGaps[rerunOne])
	if l.nextKind == nil {
		l.nextKind = map[rerunKind]time.Time{}
	}
	l.nextKind[kind] = now.Add(rerunGaps[kind])
}
