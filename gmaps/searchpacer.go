package gmaps

import (
	"context"
	"fmt"
	"math/rand/v2"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gosom/scrapemate"
)

// SearchPacer spaces Google searches across all workers: each search starts
// a random delay in [min, max] after the previous one was scheduled, so
// concurrency does not turn into bursts. With breaks, every few searches it
// also takes a long pause, like a person stepping away. A nil *SearchPacer
// never waits.
type SearchPacer struct {
	mu   sync.Mutex
	min  time.Duration
	max  time.Duration
	next time.Time
	now  func() time.Time
	rand func(n int64) int64

	breakEveryMin int
	breakEveryMax int
	breakMin      time.Duration
	breakMax      time.Duration
	sinceBreak    int
	nextBreakAt   int
}

// longWaitLog is the wait above which Wait logs that it is pausing.
const longWaitLog = time.Minute

// NewSearchPacer returns a pacer with delays in [minDelay, maxDelay], or nil
// when maxDelay is not positive.
func NewSearchPacer(minDelay, maxDelay time.Duration) *SearchPacer {
	if maxDelay <= 0 {
		return nil
	}

	minDelay = min(max(minDelay, 0), maxDelay)

	return &SearchPacer{
		min:  minDelay,
		max:  maxDelay,
		now:  time.Now,
		rand: rand.Int64N,
	}
}

// WithBreaks makes the pacer pause for a random time in [lo, hi] after a
// random number of searches in [everyMin, everyMax]. It returns p; a nil
// pacer gets one without per-search delay. everyMin < 1 or hi <= 0 disables
// breaks.
func (p *SearchPacer) WithBreaks(everyMin, everyMax int, lo, hi time.Duration) *SearchPacer {
	if everyMin < 1 || hi <= 0 {
		return p
	}

	if p == nil {
		p = &SearchPacer{now: time.Now, rand: rand.Int64N}
	}

	p.breakEveryMin = everyMin
	p.breakEveryMax = max(everyMax, everyMin)
	p.breakMin = min(max(lo, 0), hi)
	p.breakMax = hi
	p.nextBreakAt = p.randInt(p.breakEveryMin, p.breakEveryMax)

	return p
}

// randInt returns an int in [lo, hi].
func (p *SearchPacer) randInt(lo, hi int) int {
	if hi <= lo {
		return lo
	}

	return lo + int(p.rand(int64(hi-lo+1)))
}

// randDur returns a duration in [lo, hi].
func (p *SearchPacer) randDur(lo, hi time.Duration) time.Duration {
	if span := int64(hi - lo); span > 0 {
		return lo + time.Duration(p.rand(span+1))
	}

	return lo
}

// reserve returns when the next search may start and schedules the one after.
func (p *SearchPacer) reserve() time.Time {
	p.mu.Lock()
	defer p.mu.Unlock()

	now := p.now()

	at := p.next
	if at.Before(now) {
		at = now
	}

	delay := p.randDur(p.min, p.max)

	if p.nextBreakAt > 0 {
		p.sinceBreak++

		if p.sinceBreak >= p.nextBreakAt {
			delay += p.randDur(p.breakMin, p.breakMax)
			p.sinceBreak = 0
			p.nextBreakAt = p.randInt(p.breakEveryMin, p.breakEveryMax)
		}
	}

	p.next = at.Add(delay)

	return at
}

// Wait blocks until the caller's search slot, or until ctx is done.
func (p *SearchPacer) Wait(ctx context.Context) error {
	if p == nil {
		return nil
	}

	wait := time.Until(p.reserve())
	if wait <= 0 {
		return nil
	}

	if wait >= longWaitLog {
		scrapemate.GetLoggerFromContext(ctx).Info("menu: taking a break between searches",
			"resume_at", time.Now().Add(wait).Format(time.TimeOnly), "wait", wait.Round(time.Second).String())
	}

	timer := time.NewTimer(wait)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// ParseCountRange parses "10-20" (random count in the range), "15" (fixed)
// or "" / "0" (none).
func ParseCountRange(s string) (lo, hi int, err error) {
	s = strings.TrimSpace(s)
	if s == "" || s == "0" {
		return 0, 0, nil
	}

	a, b, isRange := strings.Cut(s, "-")
	if !isRange {
		b = a
	}

	lo, err = strconv.Atoi(strings.TrimSpace(a))
	if err != nil {
		return 0, 0, fmt.Errorf("invalid count %q: %w", s, err)
	}

	hi, err = strconv.Atoi(strings.TrimSpace(b))
	if err != nil {
		return 0, 0, fmt.Errorf("invalid count %q: %w", s, err)
	}

	if lo < 1 || hi < lo {
		return 0, 0, fmt.Errorf("invalid count %q: want min-max with 1 <= min <= max", s)
	}

	return lo, hi, nil
}

// ParseDelayRange parses "20s-60s" (random delay in the range), "30s" (fixed)
// or "" / "0" (no delay).
func ParseDelayRange(s string) (minDelay, maxDelay time.Duration, err error) {
	s = strings.TrimSpace(s)
	if s == "" || s == "0" {
		return 0, 0, nil
	}

	lo, hi, isRange := strings.Cut(s, "-")
	if !isRange {
		hi = lo
	}

	minDelay, err = time.ParseDuration(strings.TrimSpace(lo))
	if err != nil {
		return 0, 0, fmt.Errorf("invalid delay %q: %w", s, err)
	}

	maxDelay, err = time.ParseDuration(strings.TrimSpace(hi))
	if err != nil {
		return 0, 0, fmt.Errorf("invalid delay %q: %w", s, err)
	}

	if minDelay < 0 || maxDelay < minDelay {
		return 0, 0, fmt.Errorf("invalid delay %q: want min-max with 0 <= min <= max", s)
	}

	return minDelay, maxDelay, nil
}
