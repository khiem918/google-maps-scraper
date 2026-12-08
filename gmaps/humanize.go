package gmaps

import (
	"context"
	"errors"
	"math"
	"math/rand/v2"
	"time"
	"unicode"

	"github.com/mxschmitt/playwright-go"
)

// Timing of the simulated user, in milliseconds unless noted.
const (
	keyDelayMinMs     = 45  // fastest gap between two keystrokes
	keyDelaySpanMs    = 110 // random part of a keystroke gap
	wordPauseMinMs    = 80  // extra pause after a space
	wordPauseSpanMs   = 220
	hesitationChance  = 0.04 // chance of a longer pause before a key
	hesitationMinMs   = 250
	hesitationSpanMs  = 650
	hoverMinMs        = 90 // pause over the target before pressing
	hoverSpanMs       = 260
	pressMinMs        = 45 // how long the button stays pressed
	pressSpanMs       = 80
	moveStepMinMs     = 6 // gap between two mouse move events
	moveStepSpanMs    = 10
	minMoveSteps      = 12
	maxMoveSteps      = 45
	pixelsPerMoveStep = 18
	clickMarginRatio  = 0.25 // keep clicks this far from the element edges
	scrollMinPx       = 180
	scrollSpanPx      = 420
	defaultViewportW  = 1920
	defaultViewportH  = 1080
)

// errNoBoundingBox means the element to click is not rendered.
var errNoBoundingBox = errors.New("element has no bounding box")

// point is a position in CSS pixels.
type point struct {
	X, Y float64
}

// randSource is the randomness the simulated user needs (*rand.Rand).
type randSource interface {
	Float64() float64
	IntN(n int) int
}

// humanActor drives a page like a person: real (trusted) mouse events moving
// along curves, irregular typing, and reading pauses with scrolling. It is
// used by one job at a time and is not safe for concurrent use.
type humanActor struct {
	page   playwright.Page
	rnd    randSource
	cursor point
	placed bool
}

// newHumanActor returns an actor for page, or nil when page is nil.
func newHumanActor(page playwright.Page) *humanActor {
	if page == nil {
		return nil
	}

	return &humanActor{
		page: page,
		rnd:  rand.New(rand.NewPCG(rand.Uint64(), rand.Uint64())), //nolint:gosec // behaviour jitter, not security
	}
}

// randDuration returns a duration in [minMs, minMs+spanMs) milliseconds.
func randDuration(rnd randSource, minMs, spanMs int) time.Duration {
	if spanMs <= 0 {
		return time.Duration(minMs) * time.Millisecond
	}

	return time.Duration(minMs+rnd.IntN(spanMs)) * time.Millisecond
}

// randBetween returns a duration in [lo, hi].
func randBetween(rnd randSource, lo, hi time.Duration) time.Duration {
	if hi <= lo {
		return lo
	}

	return lo + time.Duration(rnd.Float64()*float64(hi-lo))
}

// keyDelay returns the pause before typing r, after prev: irregular gaps,
// longer after a space and an occasional hesitation.
func keyDelay(rnd randSource, prev, r rune) time.Duration {
	// The mean of two uniforms clusters around the middle like real typing.
	d := time.Duration(keyDelayMinMs+(rnd.IntN(keyDelaySpanMs)+rnd.IntN(keyDelaySpanMs))/2) * time.Millisecond

	if unicode.IsSpace(prev) || unicode.IsPunct(prev) {
		d += randDuration(rnd, wordPauseMinMs, wordPauseSpanMs)
	}

	if !unicode.IsSpace(r) && rnd.Float64() < hesitationChance {
		d += randDuration(rnd, hesitationMinMs, hesitationSpanMs)
	}

	return d
}

// clickPoint returns a random point inside box, away from its edges.
func clickPoint(rnd randSource, box playwright.Rect) point {
	jitter := func(start, size float64) float64 {
		inner := size * (1 - 2*clickMarginRatio)

		return start + size*clickMarginRatio + rnd.Float64()*inner
	}

	return point{X: jitter(box.X, box.Width), Y: jitter(box.Y, box.Height)}
}

// mousePath returns the points of a curved movement from start to end: a
// cubic Bézier with random control points and ease-in-out timing, ending
// exactly on end.
func mousePath(rnd randSource, start, end point) []point {
	const (
		bulge      = 0.5 // how far control points stray from the line, relative to the distance
		firstCtrlT = 0.3
		lastCtrlT  = 0.7
	)

	dist := math.Hypot(end.X-start.X, end.Y-start.Y)
	steps := min(max(int(dist/pixelsPerMoveStep), minMoveSteps), maxMoveSteps)

	offset := func() float64 { return (rnd.Float64() - 0.5) * dist * bulge }
	c1 := point{X: start.X + (end.X-start.X)*firstCtrlT + offset(), Y: start.Y + (end.Y-start.Y)*firstCtrlT + offset()}
	c2 := point{X: start.X + (end.X-start.X)*lastCtrlT + offset(), Y: start.Y + (end.Y-start.Y)*lastCtrlT + offset()}

	path := make([]point, 0, steps)

	for i := 1; i <= steps; i++ {
		t := float64(i) / float64(steps)
		t = t * t * (3 - 2*t) // smoothstep: slow start and end

		u := 1 - t
		path = append(path, point{
			X: u*u*u*start.X + 3*u*u*t*c1.X + 3*u*t*t*c2.X + t*t*t*end.X,
			Y: u*u*u*start.Y + 3*u*u*t*c1.Y + 3*u*t*t*c2.Y + t*t*t*end.Y,
		})
	}

	path[len(path)-1] = end

	return path
}

// viewport returns the page viewport size.
func (h *humanActor) viewport() (width, height float64) {
	if size := h.page.ViewportSize(); size != nil && size.Width > 0 && size.Height > 0 {
		return float64(size.Width), float64(size.Height)
	}

	return defaultViewportW, defaultViewportH
}

// randomPointIn returns a point in the given fraction ranges of the viewport.
func (h *humanActor) randomPointIn(xFrom, xSpan, yFrom, ySpan float64) point {
	w, hgt := h.viewport()

	return point{X: w * (xFrom + xSpan*h.rnd.Float64()), Y: hgt * (yFrom + ySpan*h.rnd.Float64())}
}

// moveTo moves the mouse along a curve to target. The first move starts from
// a plausible spot in the middle of the page.
func (h *humanActor) moveTo(ctx context.Context, target point) error {
	const (
		startXFrom, startXSpan = 0.3, 0.4
		startYFrom, startYSpan = 0.2, 0.4
	)

	if !h.placed {
		h.cursor = h.randomPointIn(startXFrom, startXSpan, startYFrom, startYSpan)
		h.placed = true
	}

	for _, p := range mousePath(h.rnd, h.cursor, target) {
		if err := h.page.Mouse().Move(p.X, p.Y); err != nil {
			return err
		}

		h.cursor = p

		if !sleepCtx(ctx, randDuration(h.rnd, moveStepMinMs, moveStepSpanMs)) {
			return ctx.Err()
		}
	}

	return nil
}

// click scrolls loc into view, moves the mouse to a random point of it,
// hovers briefly and presses: the page receives trusted pointer events.
func (h *humanActor) click(ctx context.Context, loc playwright.Locator) error {
	const visibleTimeoutMs = 5000

	if err := loc.ScrollIntoViewIfNeeded(playwright.LocatorScrollIntoViewIfNeededOptions{
		Timeout: playwright.Float(visibleTimeoutMs),
	}); err != nil {
		return err
	}

	box, err := loc.BoundingBox()
	if err != nil {
		return err
	}

	if box == nil || box.Width <= 0 || box.Height <= 0 {
		return errNoBoundingBox
	}

	if err := h.moveTo(ctx, clickPoint(h.rnd, *box)); err != nil {
		return err
	}

	if !sleepCtx(ctx, randDuration(h.rnd, hoverMinMs, hoverSpanMs)) {
		return ctx.Err()
	}

	if err := h.page.Mouse().Down(); err != nil {
		return err
	}

	sleepCtx(ctx, randDuration(h.rnd, pressMinMs, pressSpanMs))

	return h.page.Mouse().Up()
}

// typeText types text one key at a time with irregular gaps. Characters
// without a key (e.g. "ẩ") are inserted like an input method would.
func (h *humanActor) typeText(ctx context.Context, text string) error {
	prev := ' '

	for _, r := range text {
		if !sleepCtx(ctx, keyDelay(h.rnd, prev, r)) {
			return ctx.Err()
		}

		if err := h.page.Keyboard().Type(string(r)); err != nil {
			return err
		}

		prev = r
	}

	return nil
}

// press presses a key after a short, human pause.
func (h *humanActor) press(ctx context.Context, key string) error {
	if !sleepCtx(ctx, randDuration(h.rnd, hoverMinMs, hoverSpanMs)) {
		return ctx.Err()
	}

	return h.page.Keyboard().Press(key)
}

// dwell "reads" the page for a random time in [lo, hi]: it wanders the mouse,
// scrolls down a little and back up. Errors are ignored: it only shapes timing.
func (h *humanActor) dwell(ctx context.Context, lo, hi time.Duration) {
	const (
		maxScrolls           = 3
		scrollBackChance     = 0.3
		readXFrom, readXSpan = 0.2, 0.5
		readYFrom, readYSpan = 0.3, 0.5
	)

	total := randBetween(h.rnd, lo, hi)
	if total <= 0 {
		return
	}

	deadline := time.Now().Add(total)
	scrolled := 0.0

	for i := 0; i < maxScrolls && time.Now().Before(deadline); i++ {
		_ = h.moveTo(ctx, h.randomPointIn(readXFrom, readXSpan, readYFrom, readYSpan))

		dy := float64(scrollMinPx + h.rnd.IntN(scrollSpanPx))
		if i == maxScrolls-1 || h.rnd.Float64() < scrollBackChance {
			dy = -min(dy, scrolled)
		}

		if dy != 0 {
			_ = h.page.Mouse().Wheel(0, dy)
			scrolled += dy
		}

		if !sleepCtx(ctx, min(time.Until(deadline), total/maxScrolls)) {
			return
		}
	}

	if scrolled > 0 {
		_ = h.page.Mouse().Wheel(0, -scrolled)
	}

	if remaining := time.Until(deadline); remaining > 0 {
		sleepCtx(ctx, remaining)
	}
}
