package render

import (
	"bytes"
	"image/png"
	"strconv"
	"strings"
	"testing"

	"github.com/fogleman/gg"

	"github.com/softsrv/rowbot/internal/concept2"
)

func justRowResult(sportType string) concept2.Result {
	return concept2.Result{
		ID:            1,
		Date:          "2024-01-15 08:00:00",
		Distance:      5000,
		Type:          sportType,
		Time:          13477,
		TimeFormatted: "22:27.7",
		Pace:          1348,
		StrokeRate:    22,
		WorkoutType:   "JustRow",
		Calories:      320,
	}
}

// justRowResultWithHR is like justRowResult but optionally attaches a
// Result-level HeartRate summary, mirroring the "only show if actually
// reported" convention already established for the per-split HR column.
func justRowResultWithHR(sportType string, hr bool) concept2.Result {
	r := justRowResult(sportType)
	if hr {
		r.HeartRate = &concept2.HeartRateSummary{Average: 145}
	}
	return r
}

func splitsResult(hr bool) concept2.Result {
	splits := make([]concept2.Split, 5)
	for i := range splits {
		splits[i] = concept2.Split{
			Time:       6000 + int64(i)*10,
			Distance:   1000,
			StrokeRate: 20 + i,
			Calories:   80 + i,
		}
		if hr {
			splits[i].HeartRate = &concept2.HeartRateSummary{Average: 140 + i}
		}
	}
	return concept2.Result{
		ID:            2,
		Date:          "2024-01-15 08:00:00",
		Distance:      5000,
		Type:          "rower",
		Time:          30050,
		TimeFormatted: "50:05.0",
		StrokeRate:    20,
		WorkoutType:   "FixedDistanceSplits",
		Workout: concept2.Workout{
			Splits: splits,
		},
	}
}

func intervalsResult(hr bool) concept2.Result {
	intervals := make([]concept2.Split, 8)
	for i := range intervals {
		intervals[i] = concept2.Split{
			Time:       3000 + int64(i)*5,
			Distance:   750,
			StrokeRate: 24 + i,
			RestTime:   600,
			Calories:   60 + i,
		}
		if hr {
			intervals[i].HeartRate = &concept2.HeartRateSummary{Average: 150 + i}
		}
	}
	return concept2.Result{
		ID:            3,
		Date:          "2024-01-15 08:00:00",
		Distance:      6000,
		Type:          "skierg",
		Time:          24000,
		TimeFormatted: "42:15.0",
		StrokeRate:    26,
		WorkoutType:   "VariableInterval",
		Workout: concept2.Workout{
			Intervals: intervals,
		},
	}
}

func manySplitsResult() concept2.Result {
	splits := make([]concept2.Split, 40)
	for i := range splits {
		splits[i] = concept2.Split{
			Time:       500,
			Distance:   250,
			StrokeRate: 22,
			Calories:   20,
		}
	}
	return concept2.Result{
		ID:            4,
		Date:          "2024-01-15 08:00:00",
		Distance:      10000,
		Type:          "bike",
		Time:          60000,
		TimeFormatted: "100:00.0",
		StrokeRate:    22,
		WorkoutType:   "FixedDistanceSplits",
		Workout: concept2.Workout{
			Splits: splits,
		},
	}
}

func TestRenderResultPNG(t *testing.T) {
	tests := []struct {
		name        string
		result      concept2.Result
		expectPiece bool
	}{
		{"just row - no splits", justRowResult("rower"), false},
		{"just row - result-level calories, no heart rate", justRowResultWithHR("rower", false), false},
		{"just row - result-level calories and heart rate", justRowResultWithHR("rower", true), false},
		{"fixed distance splits", splitsResult(false), true},
		{"fixed distance splits with heart rate", splitsResult(true), true},
		{"interval workout", intervalsResult(false), true},
		{"interval workout with heart rate", intervalsResult(true), true},
		{"rower type", justRowResult("rower"), false},
		{"skierg type", justRowResult("skierg"), false},
		{"bike type", justRowResult("bike"), false},
		{"paddle type", justRowResult("paddle"), false},
		{"unknown type", justRowResult("jetski"), false},
		{"empty type", justRowResult(""), false},
		{"many splits truncated", manySplitsResult(), true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data, err := RenderResultPNG(tt.result)
			if err != nil {
				t.Fatalf("RenderResultPNG: %v", err)
			}
			if len(data) == 0 {
				t.Fatal("RenderResultPNG returned empty bytes")
			}

			img, err := png.Decode(bytes.NewReader(data))
			if err != nil {
				t.Fatalf("png.Decode: %v", err)
			}

			bounds := img.Bounds()
			if bounds.Dx() != canvasWidth {
				t.Errorf("width = %d, want %d", bounds.Dx(), canvasWidth)
			}

			pieces := tt.result.Workout.Pieces()
			if tt.expectPiece && len(pieces) == 0 {
				t.Fatal("test setup error: expected pieces but found none")
			}

			// Every result renders the header band and hero stats, plus —
			// only when there are pieces — the splits/intervals table
			// (column-header row included, plus a rest-time annotation row
			// after any piece that reports one). A result with no pieces
			// (e.g. JustRow) has no table at all, so its height excludes
			// the table dimensions entirely.
			rowCount := len(pieces)
			truncated := false
			if rowCount > maxTableRows {
				rowCount = maxTableRows
				truncated = true
			}
			restRows := 0
			for _, p := range pieces[:rowCount] {
				if p.RestTime > 0 {
					restRows++
				}
			}
			expected := headerHeight + heroStatsHeight
			if len(pieces) > 0 {
				expected += tableTopPad + tableHeaderHeight + rowCount*tableRowHeight + restRows*restRowHeight
				if truncated {
					expected += tableRowHeight
				}
				expected += tableBottomPad
			}
			expected += footerHeight
			if bounds.Dy() != expected {
				t.Errorf("height = %d, want %d (rowCount=%d truncated=%v)", bounds.Dy(), expected, rowCount, truncated)
			}
		})
	}
}

// TestStatsRowHeartRateColumnDoesNotAffectHeight verifies that a
// Result-level heart rate value is an extra column in the results table,
// not an extra row — so image height is identical whether or not HeartRate
// is present, even though width per column shrinks to fit the additional
// column.
func TestStatsRowHeartRateColumnDoesNotAffectHeight(t *testing.T) {
	without, err := RenderResultPNG(justRowResultWithHR("rower", false))
	if err != nil {
		t.Fatalf("RenderResultPNG (no HR): %v", err)
	}
	with, err := RenderResultPNG(justRowResultWithHR("rower", true))
	if err != nil {
		t.Fatalf("RenderResultPNG (with HR): %v", err)
	}

	imgWithout, err := png.Decode(bytes.NewReader(without))
	if err != nil {
		t.Fatalf("png.Decode (no HR): %v", err)
	}
	imgWith, err := png.Decode(bytes.NewReader(with))
	if err != nil {
		t.Fatalf("png.Decode (with HR): %v", err)
	}

	if imgWithout.Bounds().Dx() != imgWith.Bounds().Dx() {
		t.Errorf("width differs: without HR = %d, with HR = %d", imgWithout.Bounds().Dx(), imgWith.Bounds().Dx())
	}
	if imgWithout.Bounds().Dy() != imgWith.Bounds().Dy() {
		t.Errorf("height differs: without HR = %d, with HR = %d", imgWithout.Bounds().Dy(), imgWith.Bounds().Dy())
	}
}

func TestSportLabelAndColor(t *testing.T) {
	tests := []struct {
		sportType string
		wantLabel string
		wantColor int
	}{
		// Rowing family.
		{"rower", "Rowing", 0x4A90D9},
		{"dynamic", "Dynamic Rower", 0x4A90D9},
		{"slides", "Slides", 0x4A90D9},
		{"water", "Water", 0x4A90D9},
		// Ski family.
		{"skierg", "Skiing", 0x5B9BD5},
		{"snow", "Snow", 0x5B9BD5},
		{"rollerski", "Roller Ski", 0x5B9BD5},
		// Bike — note the real API key is "bike", not "bikeerg".
		{"bike", "Cycling", 0xED7D31},
		// Paddle and MultiErg get their own accent colors.
		{"paddle", "Paddling", 0x2FA89A},
		{"multierg", "MultiErg", 0x8B5FBF},
		// Fallbacks.
		{"", "Result", 0x4A90D9},
		{"jetski", "Jetski", 0x4A90D9},
	}

	for _, tt := range tests {
		t.Run(tt.sportType, func(t *testing.T) {
			label, color := sportLabelAndColor(tt.sportType)
			if label != tt.wantLabel {
				t.Errorf("label = %q, want %q", label, tt.wantLabel)
			}
			if color != tt.wantColor {
				t.Errorf("color = %#x, want %#x", color, tt.wantColor)
			}
		})
	}
}

// statsResult has a value distinct per stat, and a piece total (2 x 1000 m)
// that differs from result.Distance, so a swapped stat or a Distance summed
// from Splits or from Intervals fails. Pieces take the shape Concept2 sends:
// interval workout types carry Workout.Intervals with rest; every other type
// (splits, JustRow, empty) carries Workout.Splits with no rest.
func statsResult(workoutType string, distance float64) concept2.Result {
	var workout concept2.Workout
	if strings.Contains(workoutType, "Interval") {
		piece := concept2.Split{Time: 3000, Distance: 1000, RestTime: 600, Calories: 50}
		workout.Intervals = []concept2.Split{piece, piece}
	} else {
		piece := concept2.Split{Time: 3000, Distance: 1000, Calories: 50}
		workout.Splits = []concept2.Split{piece, piece}
	}
	return concept2.Result{
		Distance:    distance,
		Type:        "rower",
		Time:        13477,
		Calories:    320,
		WorkoutType: workoutType,
		Workout:     workout,
	}
}

func TestHeroStats(t *testing.T) {
	got := heroStats(statsResult("VariableInterval", 5000))
	want := []heroStat{
		{"Distance", "5,000 m"},
		{"Time", "22:27.7"},
		{"Avg pace", "2:14.7"},
		{"Avg watts", "143"},
		{"Calories", "320"},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d stats %v, want %d", len(got), got, len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("stat %d = %v, want %v", i, got[i], want[i])
		}
	}
}

func TestHeroStatsDistanceIsResultDistance(t *testing.T) {
	tests := []struct {
		name   string
		result concept2.Result
		want   string
	}{
		{"just row, no pieces", justRowResult("rower"), "5,000 m"},
		{"fixed time splits", statsResult("FixedTimeSplits", 7412), "7,412 m"},
		{"fixed distance splits", statsResult("FixedDistanceSplits", 5000), "5,000 m"},
		{"variable interval with rest", statsResult("VariableInterval", 3000), "3,000 m"},
		{"fixed distance interval with rest", statsResult("FixedDistanceInterval", 21097), "21.1 km"},
		{"under a kilometre", statsResult("JustRow", 950), "950 m"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Guard the fixture: pieces must be shaped as Concept2 sends
			// them, and their total must differ from result.Distance.
			w := tt.result.Workout
			if strings.HasSuffix(tt.result.WorkoutType, "Splits") && (len(w.Splits) == 0 || len(w.Intervals) > 0) {
				t.Fatalf("fixture: %s must carry Workout.Splits only", tt.result.WorkoutType)
			}
			var sum float64
			for _, p := range w.Pieces() {
				if !w.IsIntervals() && p.RestTime != 0 {
					t.Fatalf("fixture: split carries rest time %d", p.RestTime)
				}
				sum += p.Distance
			}
			if len(w.Pieces()) > 0 && sum == tt.result.Distance {
				t.Fatalf("fixture: piece total %.0f equals result.Distance", sum)
			}
			stats := heroStats(tt.result)
			if stats[0].label != "Distance" || stats[0].value != tt.want {
				t.Errorf("first stat = %v, want Distance %q", stats[0], tt.want)
			}
		})
	}
}

func TestHeaderSubtitleIsEmpty(t *testing.T) {
	for _, wt := range []string{"JustRow", "FixedDistanceSplits", "FixedTimeSplits", "VariableInterval", "FixedDistanceInterval", ""} {
		t.Run(wt, func(t *testing.T) {
			if got := headerSubtitle(statsResult(wt, 5000)); got != "" {
				t.Errorf("headerSubtitle(%q) = %q, want empty", wt, got)
			}
		})
	}
}

// TestWorkoutTypeIsNotDrawn renders the same result under different
// workout types: with no subtitle drawn, the images are byte-identical.
func TestWorkoutTypeIsNotDrawn(t *testing.T) {
	var first []byte
	for _, wt := range []string{"", "JustRow", "FixedTimeSplits", "FixedDistanceSplits"} {
		data, err := RenderResultPNG(statsResult(wt, 5000))
		if err != nil {
			t.Fatalf("RenderResultPNG(%q): %v", wt, err)
		}
		if first == nil {
			first = data
		} else if !bytes.Equal(first, data) {
			t.Errorf("image for workout type %q differs from the one with no type: text is drawn beside the activity type", wt)
		}
	}
}

// TestHeroStatsFitTheirSlot measures the widest value and label the band
// can show with the faces drawHeroStats uses, against one slot's width.
func TestHeroStatsFitTheirSlot(t *testing.T) {
	slot := float64(canvasWidth-2*marginX) / float64(len(heroStats(concept2.Result{})))
	if slot < 117 || slot > 118 {
		t.Fatalf("slot = %.1f, want about 117", slot)
	}

	dc := gg.NewContext(1, 1)
	dc.SetFontFace(loadFace(fontMonoBold, heroValueSize))
	for _, v := range []string{"100:00.0", "120:00.0", "9,999 m", "100.0 km", "21.1 km", "1000", "—"} {
		if w, _ := dc.MeasureString(v); w >= slot {
			t.Errorf("value %q is %.1fpx wide, slot is %.1fpx", v, w, slot)
		}
	}

	dc.SetFontFace(loadFace(fontMonoBold, heroLabelSize))
	for _, s := range heroStats(concept2.Result{}) {
		if w := trackedWidth(dc, strings.ToUpper(s.label), heroLabelTracking); w >= slot {
			t.Errorf("label %q is %.1fpx wide, slot is %.1fpx", s.label, w, slot)
		}
	}
}

// TestPreviewsRender renders each of the three mock-up previews the
// cmd_dump harness writes, and checks what the coach will see on them.
func TestPreviewsRender(t *testing.T) {
	want := map[string]struct {
		outPath, distance, time, timeFormatted string
		calories                               int
	}{
		"timesplits":     {"tmp/mockup-time.png", "7,410 m", "30:00.0", "30:00.0", 456},
		"distsplits":     {"tmp/mockup-distance.png", "5,000 m", "20:12.0", "20:12.0", 310},
		"intervals-rest": {"tmp/mockup-intervals-rest.png", "3,000 m", "11:24.0", "17:24.0", 198},
	}
	previews := Previews()
	if len(previews) != len(want) {
		t.Fatalf("got %d previews, want %d", len(previews), len(want))
	}
	for _, p := range previews {
		t.Run(p.Name, func(t *testing.T) {
			w, ok := want[p.Name]
			if !ok {
				t.Fatalf("unexpected preview %q", p.Name)
			}
			if p.OutPath != w.outPath {
				t.Errorf("OutPath = %q, want %q", p.OutPath, w.outPath)
			}

			// Headline totals equal the pieces' sums; rest never counts
			// towards distance or work time.
			r := p.Result
			var dist float64
			var work, rest int64
			var cal int
			for _, piece := range r.Workout.Pieces() {
				dist += piece.Distance
				work += piece.Time
				rest += piece.RestTime
				cal += piece.Calories
			}
			if len(r.Workout.Pieces()) == 0 {
				t.Fatal("preview has no pieces")
			}
			if r.Distance != dist || r.Time != work || r.Calories != cal {
				t.Errorf("totals = %.0f m, %d, %d cal; pieces sum to %.0f m, %d, %d cal",
					r.Distance, r.Time, r.Calories, dist, work, cal)
			}
			if r.TimeFormatted != w.timeFormatted || formatDuration(work+rest) != w.timeFormatted {
				t.Errorf("TimeFormatted = %q, want %q (work plus rest)", r.TimeFormatted, w.timeFormatted)
			}

			labels := []string{"Distance", "Time", "Avg pace", "Avg watts", "Calories"}
			stats := heroStats(r)
			if len(stats) != len(labels) {
				t.Fatalf("got %d stats %v, want %d", len(stats), stats, len(labels))
			}
			for i, l := range labels {
				if stats[i].label != l {
					t.Errorf("stat %d label = %q, want %q", i, stats[i].label, l)
				}
			}
			if stats[0].value != w.distance || stats[0].value != formatDistance(dist) {
				t.Errorf("Distance = %q, want %q", stats[0].value, w.distance)
			}
			if stats[1].value != w.time {
				t.Errorf("Time = %q, want %q", stats[1].value, w.time)
			}
			if stats[4].value != strconv.Itoa(w.calories) {
				t.Errorf("Calories = %q, want %d", stats[4].value, w.calories)
			}
			if got := headerSubtitle(r); got != "" {
				t.Errorf("headerSubtitle = %q, want empty", got)
			}

			data, err := RenderResultPNG(r)
			if err != nil {
				t.Fatalf("RenderResultPNG: %v", err)
			}
			img, err := png.Decode(bytes.NewReader(data))
			if err != nil {
				t.Fatalf("png.Decode: %v", err)
			}
			if got := img.Bounds().Dx(); got != canvasWidth {
				t.Errorf("width = %d, want %d", got, canvasWidth)
			}
		})
	}
}
