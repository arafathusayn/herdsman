package context

import (
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Codes of the problems Check reports.
const (
	CodeMalformed     = "malformed"
	CodeMissingParent = "missing-parent"
	CodeCycle         = "cycle"
	CodeNotMonotone   = "not-monotone"
)

const eventExt = ".md"

// Problem is one thing wrong with one event file.
type Problem struct {
	File   string `json:"file"`
	Code   string `json:"code"`
	Detail string `json:"detail"`
}

// Report is the result of Check: Events counts the files that parsed.
type Report struct {
	Events   int       `json:"events"`
	Problems []Problem `json:"problems"`
}

// Check validates the chronology. Problems in the files are in the report; the
// error is only for a folder that cannot be read.
func Check(folder string) (Report, error) {
	report, _, err := inspect(folder)
	return report, err
}

func inspect(folder string) (Report, []Event, error) {
	events, problems, err := load(folder)
	if err != nil {
		return Report{}, nil, err
	}
	problems = append(problems, graphProblems(events)...)
	problems = append(problems, orderProblems(events)...)
	slices.SortStableFunc(problems, func(a, b Problem) int { return cmp.Compare(a.File, b.File) })
	return Report{Events: len(events), Problems: problems}, events, nil
}

// load parses the events folder. Events come back in id order, and each file
// that is no valid event is a problem. Dot files are not events.
func load(folder string) ([]Event, []Problem, error) {
	if err := refuseLinkedEvents(folder); err != nil {
		return nil, nil, err
	}
	dir := filepath.Join(folder, EventsDir)
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil, nil, fmt.Errorf("%w: %s", ErrNotContextRepo, folder)
	}
	if err != nil {
		return nil, nil, err
	}
	var events []Event
	var problems []Problem
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		e, err := loadFile(dir, entry)
		if err != nil {
			problems = append(problems, Problem{File: name, Code: CodeMalformed, Detail: err.Error()})
			continue
		}
		events = append(events, e)
	}
	return events, problems, nil
}

func loadFile(dir string, entry os.DirEntry) (Event, error) {
	name := entry.Name()
	if !entry.Type().IsRegular() {
		return Event{}, malformed("not a regular file")
	}
	data, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		return Event{}, err
	}
	e, err := parseEvent(data)
	if err != nil {
		return Event{}, err
	}
	if name != e.ID+eventExt {
		return Event{}, malformed("the file name does not match id %s", e.ID)
	}
	return e, nil
}

// graphProblems reports parents that do not exist and events on a cycle.
func graphProblems(events []Event) []Problem {
	var problems []Problem
	known := make(map[string]bool, len(events))
	for _, e := range events {
		known[e.ID] = true
	}
	parents := make(map[string][]string, len(events))
	children := make(map[string][]string, len(events))
	for _, e := range events {
		for _, parent := range e.Parents {
			if !known[parent] {
				problems = append(problems, Problem{File: e.ID + eventExt, Code: CodeMissingParent, Detail: "parent " + parent + " does not exist"})
				continue
			}
			parents[e.ID] = append(parents[e.ID], parent)
			children[parent] = append(children[parent], e.ID)
		}
	}
	cyclic := onCycle(events, parents, children)
	for _, e := range events {
		if cyclic[e.ID] {
			problems = append(problems, Problem{File: e.ID + eventExt, Code: CodeCycle, Detail: "the event is its own ancestor"})
		}
	}
	return problems
}

// onCycle returns the events that are their own ancestor. Two events reach each
// other exactly when they share a cycle, so it finds the groups that do: one
// walk along the children orders the events by when they are finished, and a
// walk along the parents, latest finished first, stays inside one group.
func onCycle(events []Event, parents, children map[string][]string) map[string]bool {
	var finished []string
	seen := make(map[string]bool, len(events))
	for _, e := range events {
		finished = append(finished, walk(e.ID, children, seen)...)
	}
	cyclic := map[string]bool{}
	clear(seen)
	for _, id := range slices.Backward(finished) {
		group := walk(id, parents, seen)
		if len(group) == 1 && !slices.Contains(parents[id], id) {
			continue
		}
		for _, member := range group {
			cyclic[member] = true
		}
	}
	return cyclic
}

// walk follows the links from id to every event not seen yet, depth first, and
// returns them in the order they are finished. It keeps its own stack, because
// a history can be long.
func walk(id string, links map[string][]string, seen map[string]bool) []string {
	if seen[id] {
		return nil
	}
	seen[id] = true
	type step struct {
		id   string
		next int // the link to follow next
	}
	var finished []string
	stack := []step{{id: id}}
	for len(stack) > 0 {
		top := &stack[len(stack)-1]
		if top.next == len(links[top.id]) {
			finished = append(finished, top.id)
			stack = stack[:len(stack)-1]
			continue
		}
		to := links[top.id][top.next]
		top.next++
		if !seen[to] {
			seen[to] = true
			stack = append(stack, step{id: to})
		}
	}
	return finished
}

// orderProblems holds each actor to one order: ids, times and parent links
// must agree. Events is in id order.
func orderProblems(events []Event) []Problem {
	var problems []Problem
	last := map[string]Event{}
	actor := make(map[string]string, len(events))
	for _, e := range events {
		actor[e.ID] = e.Actor
	}
	for _, e := range events {
		if prev, ok := last[e.Actor]; ok && e.At.Before(prev.At) {
			problems = append(problems, Problem{File: e.ID + eventExt, Code: CodeNotMonotone, Detail: "earlier than " + prev.ID + " by the same actor"})
		}
		last[e.Actor] = e
		for _, parent := range e.Parents {
			if parent > e.ID && actor[parent] == e.Actor {
				problems = append(problems, Problem{File: e.ID + eventExt, Code: CodeNotMonotone, Detail: "sorts before its parent " + parent + " by the same actor"})
			}
		}
	}
	return problems
}

// heads lists the events no other event names as a parent, in id order.
func heads(events []Event) []string {
	named := map[string]bool{}
	for _, e := range events {
		for _, parent := range e.Parents {
			named[parent] = true
		}
	}
	out := []string{}
	for _, e := range events {
		if !named[e.ID] {
			out = append(out, e.ID)
		}
	}
	return out
}
