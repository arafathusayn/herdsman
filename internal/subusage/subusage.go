// Package subusage reads how much of a subscription's limits is used, from what
// Claude Code, Codex and Antigravity say about themselves.
package subusage

import (
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"math"
	"math/big"
	"slices"
	"strings"
	"time"
)

// State says whether a service gave a percentage for a limit.
type State string

const (
	StateReported      State = "reported"
	StateNotReported   State = "not_reported"
	StateNotApplicable State = "not_applicable"
)

// Reading is one limit of one service at one moment.
type Reading struct {
	Service  string        // "claude", "codex" or "antigravity"
	Plan     string        // empty when not given
	Group    string        // the service's own name of the limit
	Window   time.Duration // 0 when the length is not given
	Used     *float64      // percentage used; nil unless State is StateReported
	ResetsAt *time.Time    // UTC; nil when not given
	Observed time.Time     // the now argument
	State    State
}

const (
	fiveHours = 5 * time.Hour
	week      = 7 * 24 * time.Hour
)

var errNotObject = errors.New("the usage input is not a JSON object")

// ParseClaudeStatusLine reads rate_limits from Claude Code's status line input.
func ParseClaudeStatusLine(raw []byte, now time.Time) ([]Reading, error) {
	top, ok := parseObject(raw)
	if !ok {
		return nil, errNotObject
	}
	windows := map[string]time.Duration{"five_hour": fiveHours, "seven_day": week}
	limits, _ := top.object("rate_limits")
	var out []Reading
	for _, key := range limits.keys() {
		entry, ok := limits.object(key)
		if !ok {
			continue
		}
		r := Reading{Service: "claude", Group: key, Window: windows[key], Observed: now}
		if r.fill(entry, "used_percentage", asGiven, "resets_at", unixTime) {
			out = append(out, r)
		}
	}
	return orNotReported(out, "claude", "", now), nil
}

// ParseCodexRateLimits reads the result of the app server's
// account/rateLimits/read. The length of a window comes from the window itself:
// primary is not always the shorter one.
func ParseCodexRateLimits(raw []byte, now time.Time) ([]Reading, error) {
	top, ok := parseObject(raw)
	if !ok {
		return nil, errNotObject
	}
	limits, _ := top.object("rateLimitsByLimitId")
	if len(limits) == 0 {
		// A server without the map gives its one limit by itself.
		if raw, ok := top["rateLimits"]; ok {
			single, _ := top.object("rateLimits")
			id := single.text("limitId")
			if id == "" {
				id = "codex"
			}
			limits = object{id: raw}
		}
	}
	var out []Reading
	plan := ""
	for _, id := range limits.keys() {
		limit, _ := limits.object(id)
		limitPlan := limit.text("planType")
		if plan == "" {
			plan = limitPlan
		}
		for _, name := range []string{"primary", "secondary"} {
			window, ok := limit.object(name)
			if !ok {
				continue
			}
			r := Reading{Service: "codex", Plan: limitPlan, Group: id, Window: window.minutes("windowDurationMins"), Observed: now}
			if r.fill(window, "usedPercent", asGiven, "resetsAt", unixTime) {
				out = append(out, r)
			}
		}
	}
	return orNotReported(out, "codex", plan, now), nil
}

// ParseAntigravityStatusLine reads quota from Antigravity's status line input.
// It names the part that is left, not the part that is used.
func ParseAntigravityStatusLine(raw []byte, now time.Time) ([]Reading, error) {
	top, ok := parseObject(raw)
	if !ok {
		return nil, errNotObject
	}
	plan := top.text("plan_tier")
	quota, _ := top.object("quota")
	var out []Reading
	for _, id := range quota.keys() {
		bucket, ok := quota.object(id)
		if !ok {
			continue
		}
		r := Reading{Service: "antigravity", Plan: plan, Group: id, Observed: now}
		switch {
		case strings.HasSuffix(id, "-5h"):
			r.Window = fiveHours
		case strings.HasSuffix(id, "-weekly"):
			r.Window = week
		}
		var disabled bool
		if json.Unmarshal(bucket["disabled"], &disabled) == nil && disabled {
			r.State = StateNotApplicable
			if at, ok := rfc3339Time(bucket["reset_time"]); ok && at.After(now) {
				r.ResetsAt = &at
			}
			out = append(out, r)
			continue
		}
		if r.fill(bucket, "remaining_fraction", usedOfLeft, "reset_time", rfc3339Time) {
			out = append(out, r)
		}
	}
	return orNotReported(out, "antigravity", plan, now), nil
}

// object is a JSON object without its null values: a null counts as absent.
type object map[string]json.RawMessage

func parseObject(raw []byte) (object, bool) {
	var o object
	if json.Unmarshal(raw, &o) != nil || o == nil {
		return nil, false
	}
	maps.DeleteFunc(o, func(_ string, v json.RawMessage) bool { return bytes.Equal(v, []byte("null")) })
	return o, true
}

func (o object) keys() []string { return slices.Sorted(maps.Keys(o)) }

func (o object) object(key string) (object, bool) { return parseObject(o[key]) }

// text is the string at key, or "" when there is none.
func (o object) text(key string) string {
	var s string
	if json.Unmarshal(o[key], &s) != nil {
		return ""
	}
	return s
}

// minutes is the length at key, or 0 when it is no length that a Duration holds.
func (o object) minutes(key string) time.Duration {
	var n float64
	if json.Unmarshal(o[key], &n) != nil {
		return 0
	}
	if n *= float64(time.Minute); n <= 0 || n >= math.MaxInt64 {
		return 0
	}
	return time.Duration(n)
}

// fill takes the percentage and the reset time from entry. It reports false when
// the entry cannot be used: a value that is there but unreadable, a percentage
// below 0, or a window that has ended.
func (r *Reading) fill(entry object, usedKey string, convert func(float64) float64, resetKey string, parseTime func(json.RawMessage) (time.Time, bool)) bool {
	r.State = StateNotReported
	if raw, ok := entry[usedKey]; ok {
		var used float64
		if json.Unmarshal(raw, &used) != nil {
			return false
		}
		used = convert(used)
		if used < 0 || math.IsInf(used, 0) || used == 0 && belowZero(raw) {
			return false
		}
		used = math.Abs(used) // -0 is 0
		r.Used, r.State = &used, StateReported
	}
	if raw, ok := entry[resetKey]; ok {
		at, ok := parseTime(raw)
		if !ok || !at.After(r.Observed) {
			return false
		}
		r.ResetsAt = &at
	}
	return true
}

// belowZero reports whether a number is negative, even one so small that a
// float64 holds it as -0.
func belowZero(number json.RawMessage) bool {
	digits, _, _ := strings.Cut(strings.ToLower(string(number)), "e")
	return strings.HasPrefix(digits, "-") && strings.ContainsAny(digits, "123456789")
}

func asGiven(used float64) float64 { return used }

func usedOfLeft(fraction float64) float64 { return (1 - fraction) * 100 }

// unixTime reads seconds since 1970, up to the last year that RFC 3339 can write.
// It is exact to the nanosecond, which a float64 is not.
func unixTime(raw json.RawMessage) (time.Time, bool) {
	const lastSecond = 253402300799
	var seconds float64
	if json.Unmarshal(raw, &seconds) != nil || seconds < 0 || seconds > lastSecond {
		return time.Time{}, false
	}
	exact, _, err := big.ParseFloat(string(raw), 10, 128, big.ToNearestEven)
	if err != nil {
		return time.Time{}, false
	}
	exact.Mul(exact, big.NewFloat(1e9))
	nanos, _ := exact.Add(exact, big.NewFloat(0.5)).Int(nil)
	whole, part := new(big.Int).DivMod(nanos, big.NewInt(1e9), new(big.Int))
	return time.Unix(whole.Int64(), part.Int64()).UTC(), true
}

func rfc3339Time(raw json.RawMessage) (time.Time, bool) {
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return time.Time{}, false
	}
	var at time.Time
	if at.UnmarshalText([]byte(s)) != nil {
		return time.Time{}, false
	}
	// It takes offsets that do not exist, such as +24:60. Two digits compare
	// as text.
	if !strings.HasSuffix(s, "Z") {
		if offset := s[len(s)-len("00:00"):]; offset[:2] > "23" || offset[3:] > "59" {
			return time.Time{}, false
		}
	}
	return at.UTC(), true
}

// orNotReported never leaves a list empty: no usable entry is an answer too.
func orNotReported(readings []Reading, service, plan string, now time.Time) []Reading {
	if len(readings) == 0 {
		return []Reading{{Service: service, Plan: plan, Observed: now, State: StateNotReported}}
	}
	return readings
}
