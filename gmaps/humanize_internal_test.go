package gmaps

import (
	"math"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/mxschmitt/playwright-go"
	"github.com/stretchr/testify/require"
)

func testRand() *rand.Rand {
	return rand.New(rand.NewPCG(1, 2)) //nolint:gosec // deterministic test jitter
}

func TestMousePathCurvesToTarget(t *testing.T) {
	rnd := testRand()
	start, end := point{X: 100, Y: 100}, point{X: 900, Y: 500}

	path := mousePath(rnd, start, end)

	require.GreaterOrEqual(t, len(path), minMoveSteps)
	require.LessOrEqual(t, len(path), maxMoveSteps)
	require.Equal(t, end, path[len(path)-1], "the path ends exactly on the target")

	// A straight line has no point off the start-end segment; a curve does.
	maxOff := 0.0

	for _, p := range path {
		off := math.Abs((end.Y-start.Y)*p.X-(end.X-start.X)*p.Y+end.X*start.Y-end.Y*start.X) /
			math.Hypot(end.X-start.X, end.Y-start.Y)
		maxOff = math.Max(maxOff, off)
	}

	require.Greater(t, maxOff, 1.0, "the movement is not a straight line")
}

func TestMousePathShortMoveHasMinimumSteps(t *testing.T) {
	path := mousePath(testRand(), point{X: 10, Y: 10}, point{X: 12, Y: 11})

	require.Len(t, path, minMoveSteps)
}

func TestClickPointStaysInsideMargins(t *testing.T) {
	rnd := testRand()
	box := playwright.Rect{X: 100, Y: 200, Width: 200, Height: 40}

	for range 500 {
		p := clickPoint(rnd, box)

		require.GreaterOrEqual(t, p.X, box.X+box.Width*clickMarginRatio)
		require.LessOrEqual(t, p.X, box.X+box.Width*(1-clickMarginRatio))
		require.GreaterOrEqual(t, p.Y, box.Y+box.Height*clickMarginRatio)
		require.LessOrEqual(t, p.Y, box.Y+box.Height*(1-clickMarginRatio))
	}
}

func TestKeyDelayIsIrregularAndPausesBetweenWords(t *testing.T) {
	rnd := testRand()

	seen := map[time.Duration]bool{}

	var inWord, afterSpace time.Duration

	const samples = 2000

	for range samples {
		d := keyDelay(rnd, 'a', 'b')
		require.GreaterOrEqual(t, d, keyDelayMinMs*time.Millisecond)

		seen[d] = true
		inWord += d
		afterSpace += keyDelay(rnd, ' ', 'b')
	}

	require.Greater(t, len(seen), 20, "keystroke gaps vary")
	require.Greater(t, afterSpace, inWord, "typing slows down between words")
}

func TestRandBetween(t *testing.T) {
	rnd := testRand()

	require.Equal(t, 2*time.Second, randBetween(rnd, 2*time.Second, time.Second))

	for range 100 {
		d := randBetween(rnd, time.Second, 2*time.Second)
		require.GreaterOrEqual(t, d, time.Second)
		require.LessOrEqual(t, d, 2*time.Second)
	}
}

func TestNewHumanActorNilPage(t *testing.T) {
	require.Nil(t, newHumanActor(nil))
}

func TestSearchPacerTakesBreaks(t *testing.T) {
	p := NewSearchPacer(10*time.Second, 10*time.Second).WithBreaks(3, 3, time.Minute, time.Minute)

	now := time.Unix(0, 0)
	p.now = func() time.Time { return now }

	var starts []time.Time
	for range 7 {
		starts = append(starts, p.reserve())
	}

	gaps := make([]time.Duration, 0, len(starts)-1)
	for i := 1; i < len(starts); i++ {
		gaps = append(gaps, starts[i].Sub(starts[i-1]))
	}

	require.Equal(t, []time.Duration{
		10 * time.Second, 10 * time.Second, 70 * time.Second, // break after the 3rd search
		10 * time.Second, 10 * time.Second, 70 * time.Second, // and after the 6th
	}, gaps)
}

func TestSearchPacerBreaksWithoutDelay(t *testing.T) {
	p := (*SearchPacer)(nil).WithBreaks(2, 2, time.Minute, time.Minute)
	require.NotNil(t, p)

	now := time.Unix(0, 0)
	p.now = func() time.Time { return now }

	require.Equal(t, now, p.reserve())
	require.Equal(t, now, p.reserve())
	require.Equal(t, now.Add(time.Minute), p.reserve())
}

func TestSearchPacerBreaksDisabled(t *testing.T) {
	require.Nil(t, (*SearchPacer)(nil).WithBreaks(0, 0, time.Minute, time.Minute))
	require.Nil(t, (*SearchPacer)(nil).WithBreaks(5, 10, 0, 0))
}

func TestParseCountRange(t *testing.T) {
	cases := []struct {
		in      string
		lo, hi  int
		wantErr bool
	}{
		{in: "", lo: 0, hi: 0},
		{in: "0", lo: 0, hi: 0},
		{in: "15", lo: 15, hi: 15},
		{in: "10-20", lo: 10, hi: 20},
		{in: " 3 - 5 ", lo: 3, hi: 5},
		{in: "20-10", wantErr: true},
		{in: "x", wantErr: true},
		{in: "-1", wantErr: true},
	}

	for _, tc := range cases {
		lo, hi, err := ParseCountRange(tc.in)
		if tc.wantErr {
			require.Error(t, err, tc.in)

			continue
		}

		require.NoError(t, err, tc.in)
		require.Equal(t, tc.lo, lo, tc.in)
		require.Equal(t, tc.hi, hi, tc.in)
	}
}
