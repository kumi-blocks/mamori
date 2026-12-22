package domain

import (
	"errors"
	"fmt"
	"time"
)

const clockLayout = "15:04"

// hours is a window in minutes since local midnight.
type hours struct {
	from, to int
}

func parseWindow(w Window) (hours, error) {
	from, err := parseClock(w.From)
	if err != nil {
		return hours{}, err
	}
	to, err := parseClock(w.To)
	if err != nil {
		return hours{}, err
	}
	if from == to {
		return hours{}, errors.New("from and to must differ")
	}
	return hours{from: from, to: to}, nil
}

func parseClock(value string) (int, error) {
	at, err := time.Parse(clockLayout, value)
	if err != nil {
		return 0, fmt.Errorf("%q is not a time of day as HH:MM", value)
	}
	return at.Hour()*60 + at.Minute(), nil
}

func (h hours) crossesMidnight() bool { return h.to < h.from }

func (h hours) contains(minute int) bool {
	if h.crossesMidnight() {
		return minute >= h.from || minute < h.to
	}
	return minute >= h.from && minute < h.to
}

// clock is the wall clock of a limit: its zone and the hours it counts.
type clock struct {
	zone   *time.Location
	window *hours
}

// readDay is the local calendar date a moment counts on, as midnight UTC, and whether the limit counts at that hour. The
// early hours of a window that crosses midnight count on the day it opened: one night is one night, not two halves. A
// date has no DST, so a 23 or 25 hour day is still one day.
func (c clock) readDay(at time.Time) (time.Time, bool) {
	local := at.In(c.zone)
	year, month, day := local.Date()
	date := time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
	if c.window == nil {
		return date, true
	}
	minute := local.Hour()*60 + local.Minute()
	if !c.window.contains(minute) {
		return time.Time{}, false
	}
	if c.window.crossesMidnight() && minute < c.window.to {
		date = date.AddDate(0, 0, -1)
	}
	return date, true
}

// startPeriod is the first date of the period that has day: the day itself, its Monday or the 1st of its month.
func startPeriod(kind PeriodKind, day time.Time) time.Time {
	switch kind {
	case PeriodWeek:
		sinceMonday := (int(day.Weekday()) + 6) % 7
		return day.AddDate(0, 0, -sinceMonday)
	case PeriodMonth:
		return day.AddDate(0, 0, 1-day.Day())
	default:
		return day
	}
}
