package flow

import (
	"errors"
	"slices"
	"time"
	_ "time/tzdata"
)

// Fixed times are civil times. A missing minute in spring is skipped and a
// repeated minute in autumn runs at its first occurrence only.
type Timing struct {
	Kind                        string
	At, Interval                int64          `json:",omitempty"`
	Zone, Time, Missed, Overlap string         `json:",omitempty"`
	Days                        []time.Weekday `json:",omitempty"`
}

func (t Timing) check() error {
	if !slices.Contains([]string{"", "skip", "once"}, t.Missed) || !slices.Contains([]string{"", "skip", "queue", "parallel"}, t.Overlap) {
		return errors.New("invalid missed or overlap policy")
	}
	if t.Kind != "fixed_time" && (t.Zone != "" || t.Time != "" || len(t.Days) > 0) || t.Kind != "interval" && t.Interval != 0 || t.Kind != "once" && t.Kind != "interval" && t.At != 0 {
		return errors.New("incompatible timing options")
	}
	switch t.Kind {
	case "once":
		if t.At <= 0 {
			return errors.New("once requires at")
		}
	case "interval":
		if t.Interval < 1000 || t.Interval > 366*Day || t.At < 0 {
			return errors.New("expected a positive interval of one second to one year")
		}
	case "fixed_time":
		if t.Zone == "" || t.Zone == "Local" {
			return errors.New("explicit time zone required")
		}
		if _, err := time.LoadLocation(t.Zone); err != nil {
			return err
		}
		if at, err := time.Parse("15:04", t.Time); err != nil || at.Format("15:04") != t.Time {
			return errors.New("expected HH:MM")
		}
		for i, d := range t.Days {
			if d < 0 || d > 6 || slices.Contains(t.Days[:i], d) {
				return errors.New("expected unique weekdays (Sunday is 0)")
			}
		}
	case "webhook", "issue", "pull":
	default:
		return errors.New("unknown timing kind")
	}
	return nil
}
func (t Timing) next(after, previous int64) int64 {
	switch t.Kind {
	case "once":
		if previous == 0 {
			return t.At
		}
	case "interval":
		start := previous
		if start == 0 {
			start = t.At
		}
		if start == 0 {
			return after + t.Interval
		}
		if start > after {
			return start
		}
		return start + ((after-start)/t.Interval+1)*t.Interval
	case "fixed_time":
		loc, err := time.LoadLocation(t.Zone)
		if err != nil {
			return 0
		}
		at, err := time.Parse("15:04", t.Time)
		if err != nil {
			return 0
		}
		day := time.UnixMilli(after).In(loc)
		for i := 0; i < 16; i++ {
			y, m, d := day.Date()
			// UTC noon is independent of time-zone transitions at local midnight.
			calendar := time.Date(y, m, d+i, at.Hour(), at.Minute(), 0, 0, time.UTC)
			if len(t.Days) > 0 && !slices.Contains(t.Days, calendar.Weekday()) {
				continue
			}
			var best int64
			for _, delta := range []time.Duration{-36 * time.Hour, 0, 36 * time.Hour} {
				_, offset := calendar.Add(delta).In(loc).Zone()
				candidate := calendar.Add(-time.Duration(offset) * time.Second).In(loc)
				if candidate.Year() != calendar.Year() || candidate.YearDay() != calendar.YearDay() || candidate.Hour() != at.Hour() || candidate.Minute() != at.Minute() {
					continue
				}
				best = nextWake(best, candidate.UnixMilli())
			}
			if best > after {
				return best
			}
		}
	}
	return 0
}
