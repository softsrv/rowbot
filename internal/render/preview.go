package render

import (
	"github.com/softsrv/rowbot/internal/concept2"
)

// Preview is one mock-up card: a named result and the file the cmd_dump
// harness writes its PNG to.
type Preview struct {
	Name    string
	OutPath string
	Result  concept2.Result
}

// Previews returns the three mock-up cards shown to reviewers: a timed
// row, a distance row and an interval row with rest. Their headline totals
// are derived from their pieces (see withPieceTotals), so the card's
// headline and its table always agree. The package's tests render each one.
func Previews() []Preview {
	return []Preview{
		{
			Name:    "timesplits",
			OutPath: "tmp/mockup-time.png",
			Result: withPieceTotals(concept2.Result{
				ID:          1010,
				Date:        "2024-01-15 08:00:00",
				Type:        "rower",
				StrokeRate:  22,
				WorkoutType: "FixedTimeSplits",
				Workout: concept2.Workout{
					Splits: makePieces(6, 3000, 1235, 0, 76),
				},
			}),
		},
		{
			Name:    "distsplits",
			OutPath: "tmp/mockup-distance.png",
			Result: withPieceTotals(concept2.Result{
				ID:          1011,
				Date:        "2024-01-15 08:00:00",
				Type:        "rower",
				StrokeRate:  22,
				WorkoutType: "FixedDistanceSplits",
				Workout: concept2.Workout{
					Splits: makePieces(5, 2424, 1000, 0, 62),
				},
			}),
		},
		{
			Name:    "intervals-rest",
			OutPath: "tmp/mockup-intervals-rest.png",
			Result: withPieceTotals(concept2.Result{
				ID:          1012,
				Date:        "2024-01-15 08:00:00",
				Type:        "rower",
				StrokeRate:  28,
				WorkoutType: "VariableInterval",
				Workout: concept2.Workout{
					Intervals: makePieces(6, 1140, 500, 600, 33),
				},
			}),
		},
	}
}

// withPieceTotals derives a result's headline totals from its pieces, so
// they cannot drift apart: Distance and Time are work only (rest excluded,
// as Concept2 reports them) and Calories is the pieces' sum. TimeFormatted
// includes rest, as the API's does.
func withPieceTotals(r concept2.Result) concept2.Result {
	r.Distance, r.Time, r.Calories = 0, 0, 0
	var rest int64
	for _, p := range r.Workout.Pieces() {
		r.Distance += p.Distance
		r.Time += p.Time
		r.Calories += p.Calories
		rest += p.RestTime
	}
	r.TimeFormatted = formatDuration(r.Time + rest)
	return r
}

// makePieces builds n identical pieces (splits or intervals) with the given
// time (tenths of a second), work distance (m), rest time (tenths) and
// calories.
func makePieces(n int, tenths int64, dist float64, rest int64, cal int) []concept2.Split {
	pieces := make([]concept2.Split, n)
	for i := range pieces {
		pieces[i] = concept2.Split{
			Time:       tenths,
			Distance:   dist,
			StrokeRate: 22,
			RestTime:   rest,
			Calories:   cal,
		}
	}
	return pieces
}
