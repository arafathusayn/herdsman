package report

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"time"
)

const day = 24 * time.Hour

// Week is a week as ISO 8601 counts them, in UTC. It begins on a Monday.
type Week struct{ Year, Number int }

var weekText = regexp.MustCompile(`^([0-9]{4})-W([0-9]{2})$`)

// ParseWeek reads a week such as 2026-W52.
func ParseWeek(text string) (Week, error) {
	parts := weekText.FindStringSubmatch(text)
	if parts == nil {
		return Week{}, errors.New("a week is written like 2026-W52")
	}
	year, _ := strconv.Atoi(parts[1])
	number, _ := strconv.Atoi(parts[2])
	w := Week{year, number}
	if y, n := w.Start().ISOWeek(); y != year || n != number {
		return Week{}, errors.New("that year does not have this week")
	}
	return w, nil
}

func (w Week) String() string { return fmt.Sprintf("%04d-W%02d", w.Year, w.Number) }

// Start is the first moment of the week.
func (w Week) Start() time.Time {
	fourth := time.Date(w.Year, time.January, 4, 0, 0, 0, 0, time.UTC) // always in week 1
	sinceMonday := (int(fourth.Weekday()) + 6) % 7
	return fourth.AddDate(0, 0, 7*(w.Number-1)-sinceMonday)
}

// End is the first moment of the week after it.
func (w Week) End() time.Time { return w.Start().AddDate(0, 0, 7) }

func (w Week) has(at time.Time) bool { return !at.Before(w.Start()) && at.Before(w.End()) }
