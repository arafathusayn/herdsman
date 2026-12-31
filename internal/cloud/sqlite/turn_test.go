package sqlite

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/change"
	"github.com/arafathusayn/herdsman/internal/cloud/figures"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
	"github.com/arafathusayn/herdsman/internal/cloud/sqlite/storetest"
	"github.com/arafathusayn/herdsman/internal/cloud/usage"
	"github.com/arafathusayn/herdsman/internal/sqlitefile"
)

// inBubble runs a test in which a wait takes no time, and in which one without an end fails.
func inBubble(t *testing.T, test func(*testing.T, *Store)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) { test(t, team(t)) })
}

type opener func(context.Context, *Store, func()) error

// These are the ways into a transaction. Those of one map wait for the same turn.
var (
	writers = map[string]opener{
		"Write": func(ctx context.Context, s *Store, in func()) error {
			return s.Write(ctx, func(Tx) error { in(); return nil })
		},
		"a change": func(ctx context.Context, s *Store, in func()) error {
			return changeStore{s}.Change(ctx, true, func(change.Tx) error { in(); return nil })
		},
		"a write of people": func(ctx context.Context, s *Store, in func()) error {
			return s.People().Write(ctx, func(context.Context, people.Tx) error { in(); return nil })
		},
		"a write of usage": func(ctx context.Context, s *Store, in func()) error {
			return s.Usage().WriteReports(ctx, func(usage.ReportTx) error { in(); return nil })
		},
	}
	readers = map[string]opener{
		"Read": func(ctx context.Context, s *Store, in func()) error {
			return s.Read(ctx, func(View) error { in(); return nil })
		},
		"a read of people": func(ctx context.Context, s *Store, in func()) error {
			return s.People().Read(ctx, func(context.Context, people.View) error { in(); return nil })
		},
	}
	lists = map[string]opener{
		"a list of usage": func(ctx context.Context, s *Store, in func()) error {
			return s.Figures().Read(ctx, func(figures.View) error { in(); return nil })
		},
	}
)

// beside runs do in another goroutine, and waits for it.
func beside(do func()) {
	done := make(chan struct{})
	go func() { defer close(done); do() }()
	<-done
}

// What waits for itself ends with the time of its caller, or with the patience of the store.
// The store works on, and Close at the end of the test does not wait.
func TestACallThatWaitsForItselfEnds(t *testing.T) {
	storetest.AllowNesting(t)
	for _, ways := range []map[string]opener{writers, readers, lists} {
		for name, open := range ways {
			for end, c := range map[string]struct {
				limit func(context.Context) (context.Context, context.CancelFunc)
				want  error
				after time.Duration
			}{
				"with its time": {func(ctx context.Context) (context.Context, context.CancelFunc) {
					return context.WithTimeout(ctx, time.Second)
				}, context.DeadlineExceeded, time.Second},
				"when its caller leaves": {func(ctx context.Context) (context.Context, context.CancelFunc) {
					ctx, leave := context.WithCancel(ctx)
					time.AfterFunc(2*time.Second, leave)
					return ctx, leave
				}, context.Canceled, 2 * time.Second},
				"with the patience of the store": {func(ctx context.Context) (context.Context, context.CancelFunc) {
					return context.WithoutCancel(ctx), func() {}
				}, ErrBusy, 30 * time.Second},
			} {
				for where, run := range map[string]func(func()){"in it": func(do func()) { do() }, "beside it": beside} {
					t.Run(name+" "+where+" "+end, func(t *testing.T) {
						inBubble(t, func(t *testing.T, s *Store) {
							var inside error
							began := time.Now()
							err := open(t.Context(), s, func() {
								ctx, cancel := c.limit(t.Context())
								defer cancel()
								run(func() { inside = open(ctx, s, func() { t.Error("two are in") }) })
							})
							if took := time.Since(began); err != nil || !errors.Is(inside, c.want) || errors.Is(inside, ErrBusy) != (c.want == ErrBusy) || took != c.after {
								t.Errorf("around it: %v, inside: %v, after %v", err, inside, took)
							}
							if err := open(t.Context(), s, func() {}); err != nil {
								t.Errorf("after it: %v", err)
							}
						})
					})
				}
			}
		}
	}
}

// For the rules of the sign-in, a busy store is one that can work later. The end of the
// caller's own time is not.
func TestABusyStoreIsUnavailable(t *testing.T) {
	storetest.AllowNesting(t)
	inBubble(t, func(t *testing.T, s *Store) {
		must(t, s.Write(t.Context(), func(Tx) error {
			nothing := func(context.Context, people.Tx) error { return nil }
			if err := s.People().Write(t.Context(), nothing); !errors.Is(err, people.ErrUnavailable) {
				t.Error(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			if err := s.People().Write(ctx, nothing); errors.Is(err, people.ErrUnavailable) || !errors.Is(err, context.DeadlineExceeded) {
				t.Error(err)
			}
			return nil
		}))
	})
}

// A write inside a read and a read inside a write wait for each other. Both end.
func TestTwoCallsThatWaitForEachOtherEnd(t *testing.T) {
	storetest.AllowNesting(t)
	inBubble(t, func(t *testing.T, s *Store) {
		in, both := make(chan struct{}, 2), make(chan struct{})
		inner, outer := make(chan error, 2), make(chan error, 2)
		cross := func(around, inside opener) {
			outer <- around(t.Context(), s, func() {
				in <- struct{}{}
				<-both
				inner <- inside(t.Context(), s, func() {})
			})
		}
		go cross(readers["Read"], writers["Write"])
		go cross(writers["Write"], readers["Read"])
		<-in
		<-in
		close(both)
		busy := 0
		for range 2 {
			if err := <-inner; errors.Is(err, ErrBusy) {
				busy++
			} else if err != nil {
				t.Error(err)
			}
			must(t, <-outer)
		}
		if busy == 0 {
			t.Error("nobody waited, so this shows nothing")
		}
	})
}

// atLog is a writer that calls before and after around each try to empty the log.
type atLog struct {
	sqlitefile.Conn
	tries         *int
	before, after func(try int)
}

func (a atLog) Query(query string, args []any, fn func(sqlitefile.Row) error) error {
	if !strings.Contains(query, "wal_checkpoint") {
		return a.Conn.Query(query, args, fn)
	}
	*a.tries++
	if a.before != nil {
		a.before(*a.tries)
	}
	err := a.Conn.Query(query, args, fn)
	if a.after != nil {
		a.after(*a.tries)
	}
	return err
}

// watchLog puts an atLog into s until the end of the test, and counts the tries.
func watchLog(t *testing.T, s *Store, before, after func(try int)) (tries *int) {
	tries = new(int)
	real := s.w
	s.w = atLog{real, tries, before, after}
	t.Cleanup(func() { s.w = real })
	return tries
}

type reading func(*Store, func(View) error) error

func readR(s *Store, fn func(View) error) error { return s.Read(context.Background(), fn) }
func readL(s *Store, fn func(View) error) error {
	return s.readOn(context.Background(), s.l, s.listing, fn)
}

// stay begins to read and returns when it sees a state of the data. end waits until the
// reader is gone.
func stay(t *testing.T, s *Store, read reading) (end func()) {
	in, goOn, ended := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		ended <- read(s, func(v View) error {
			// The first question is where the state of a reader begins.
			_, err := v.one("SELECT latest_at FROM installation", nil, func(sqlitefile.Row) {})
			close(in)
			<-goOn
			return err
		})
	}()
	<-in
	return func() {
		close(goOn)
		if err := <-ended; err != nil {
			t.Error(err)
		}
	}
}

func purgeAda(t *testing.T, s *Store) { t.Helper(); do(t, s, "person.purge", 5, "person", "ada") }

// noText fails when the log can still have purged text.
func noText(t *testing.T, s *Store) {
	t.Helper()
	if s.oldLog.Load() || logHolds(t, string(s.folder)) {
		t.Error("the text is still in the log")
	}
}

// The end of a read empties the log when it has purged text, and must not wait for the
// writer that it runs in.
func TestAReadInsideAWriteEnds(t *testing.T) {
	storetest.AllowNesting(t)
	for outer, write := range writers {
		for _, ways := range []map[string]opener{readers, lists} {
			for inner, read := range ways {
				t.Run(inner+" inside "+outer, func(t *testing.T) {
					inBubble(t, func(t *testing.T, s *Store) {
						var inside error
						began := time.Now()
						err := write(t.Context(), s, func() {
							s.oldLog.Store(true)
							inside = read(t.Context(), s, func() {})
						})
						if err != nil || inside != nil || time.Since(began) != 0 {
							t.Errorf("the write: %v, the read: %v, after %v", err, inside, time.Since(began))
						}
						noText(t, s)
					})
				})
			}
		}
	}
}

// A reader that ends directly after the writer has tried, and before it gives its turn free,
// finds the turn taken. The writer has to look again, or the text stays in the log.
func TestNoReaderFallsBetweenTheTryAndTheEnd(t *testing.T) {
	for name, read := range map[string]reading{"a read": readR, "a list": readL} {
		t.Run(name, func(t *testing.T) {
			inBubble(t, func(t *testing.T, s *Store) {
				end := stay(t, s, read)
				tries := watchLog(t, s, nil, func(try int) {
					if try == 1 {
						if !s.oldLog.Load() {
							t.Error("the log was emptied beside a reader, so this shows nothing")
						}
						end()
					}
				})
				purgeAda(t, s)
				noText(t, s)
				if *tries != 2 {
					t.Errorf("%d tries", *tries)
				}
			})
		})
	}
}

// The same between two readers, without a writer: the last one of before empties the log,
// while another one begins and ends.
func TestNoReaderFallsBehindAnother(t *testing.T) {
	for name, two := range map[string][2]reading{"a list behind a read": {readR, readL}, "a read behind a list": {readL, readR}} {
		t.Run(name, func(t *testing.T) {
			inBubble(t, func(t *testing.T, s *Store) {
				first := stay(t, s, two[0])
				purgeAda(t, s)
				var second func()
				tries := watchLog(t, s, func(try int) {
					if try == 1 {
						second = stay(t, s, two[1])
					}
				}, func(try int) {
					if try == 1 {
						if !s.oldLog.Load() {
							t.Error("the log was emptied beside a reader, so this shows nothing")
						}
						second()
					}
				})
				first()
				noText(t, s)
				if *tries != 2 {
					t.Errorf("%d tries", *tries)
				}
			})
		})
	}
}

// Of two that read since before the purge, the last one empties the log, in either order.
func TestTheLastOfTwoReadersEmptiesTheLog(t *testing.T) {
	for name, two := range map[string][2]reading{"the list ends last": {readR, readL}, "the read ends last": {readL, readR}} {
		t.Run(name, func(t *testing.T) {
			inBubble(t, func(t *testing.T, s *Store) {
				first, last := stay(t, s, two[0]), stay(t, s, two[1])
				purgeAda(t, s)
				tries := watchLog(t, s, nil, nil)
				if first(); *tries != 0 {
					t.Error("a reader tried in vain")
				}
				last()
				noText(t, s)
			})
		})
	}
}

// While one reader stays, others come and go. The writer does not try again for each.
func TestShortReadsBesideALongOneDoNotKeepTheWriter(t *testing.T) {
	for name, two := range map[string][2]reading{"reads beside a list": {readL, readR}, "lists beside a read": {readR, readL}} {
		t.Run(name, func(t *testing.T) {
			inBubble(t, func(t *testing.T, s *Store) {
				end := stay(t, s, two[0])
				tries := watchLog(t, s, nil, func(try int) {
					if try < 20 {
						stay(t, s, two[1])()
					}
				})
				if purgeAda(t, s); *tries != 1 || !s.oldLog.Load() {
					t.Errorf("%d tries beside the long one, text waits: %v", *tries, s.oldLog.Load())
				}
				end()
				noText(t, s)
			})
		})
	}
}

// Readers follow each other, and each try meets another one. The one that has begun by then
// empties the log at its end, so the writer does not try again.
func TestReadersThatFollowEachOtherDoNotKeepTheWriter(t *testing.T) {
	inBubble(t, func(t *testing.T, s *Store) {
		end := stay(t, s, readR)
		tries := watchLog(t, s, nil, func(try int) {
			if try < 20 {
				end()
				end = stay(t, s, readR)
			}
		})
		if purgeAda(t, s); *tries != 1 {
			t.Errorf("%d tries", *tries)
		}
		s.w = s.w.(atLog).Conn
		end()
		noText(t, s)
	})
}

// Something else than our own readers keeps the log, and a short read ends during each try.
// There is an end to the tries, and a later call empties the log.
func TestShortReadsBesideAReaderElsewhereDoNotKeepTheWriter(t *testing.T) {
	short := func(t *testing.T, s *Store) func(int) {
		return func(try int) {
			if try < 20 {
				stay(t, s, readR)()
			}
		}
	}
	later := func(t *testing.T, s *Store) {
		must(t, s.Read(t.Context(), func(View) error { return nil }))
		noText(t, s)
	}
	t.Run("a reader elsewhere", func(t *testing.T) {
		inBubble(t, func(t *testing.T, s *Store) {
			other, err := sqlitefile.Open(s.folder.db(), sqlitefile.Reader, s.schema)
			must(t, err)
			defer func() { must(t, other.Close()) }()
			real := s.w
			tries := watchLog(t, s, nil, short(t, s))
			must(t, other.Tx(func(c sqlitefile.Conn) error {
				must(t, c.Query("SELECT count(*) FROM audit", nil, func(sqlitefile.Row) error { return nil }))
				purgeAda(t, s)
				return nil
			}))
			if *tries != mostTries || !s.oldLog.Load() {
				t.Errorf("%d tries, text waits: %v", *tries, s.oldLog.Load())
			}
			s.w = real
			later(t, s)
		})
	})
	t.Run("an error", func(t *testing.T) {
		inBubble(t, func(t *testing.T, s *Store) {
			real := s.w
			s.w = deaf{real}
			tries := watchLog(t, s, nil, short(t, s))
			purgeAda(t, s)
			if *tries != 1 || !s.oldLog.Load() {
				t.Errorf("%d tries, text waits: %v", *tries, s.oldLog.Load())
			}
			s.w = real
			later(t, s)
		})
	})
}

// The last try can miss the last reader: another process kept the log until then, and a read
// here ends when nobody tries any more. The text waits, and one question about the status is
// enough. The server asks it every 10 seconds.
func TestWhatTheLastTryMissesGoesWithTheNextCall(t *testing.T) {
	inBubble(t, func(t *testing.T, s *Store) {
		other, err := sqlitefile.Open(s.folder.db(), sqlitefile.Reader, s.schema)
		must(t, err)
		defer func() { must(t, other.Close()) }()
		in, goOn, left := make(chan struct{}), make(chan struct{}), make(chan error, 1)
		go func() {
			left <- other.Tx(func(c sqlitefile.Conn) error {
				err := c.Query("SELECT count(*) FROM audit", nil, func(sqlitefile.Row) error { return nil })
				close(in)
				<-goOn
				return err
			})
		}()
		<-in
		var end func()
		tries := watchLog(t, s, func(try int) {
			if try == mostTries {
				close(goOn)
				must(t, <-left)
			}
			end = stay(t, s, readR)
		}, func(int) { end() })
		purgeAda(t, s)
		if *tries != mostTries || s.readers.Load() != 0 || !s.oldLog.Load() || !logHolds(t, string(s.folder)) {
			t.Errorf("%d tries, %d readers, text waits: %v", *tries, s.readers.Load(), s.oldLog.Load())
		}
		s.w = s.w.(atLog).Conn
		_, err = s.Status(t.Context())
		must(t, err)
		noText(t, s)
	})
}

// A reader of another process keeps the log too, and this one does not see it end. The
// writer tries once.
func TestAReaderElsewhereDoesNotKeepTheWriter(t *testing.T) {
	inBubble(t, func(t *testing.T, s *Store) {
		other, err := sqlitefile.Open(s.folder.db(), sqlitefile.Reader, s.schema)
		must(t, err)
		defer func() { must(t, other.Close()) }()
		tries := watchLog(t, s, nil, func(try int) {
			if try > 20 {
				t.Fatal("it tries again and again")
			}
		})
		must(t, other.Tx(func(c sqlitefile.Conn) error {
			must(t, c.Query("SELECT count(*) FROM audit", nil, func(sqlitefile.Row) error { return nil }))
			purgeAda(t, s)
			return nil
		}))
		if *tries != 1 || !s.oldLog.Load() {
			t.Errorf("%d tries, text waits: %v", *tries, s.oldLog.Load())
		}
	})
}

// The health check tells from this error that nothing but the time was wrong.
func TestTheStatusOfABusyStoreIsLate(t *testing.T) {
	inBubble(t, func(t *testing.T, s *Store) {
		end := stay(t, s, readR)
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		if _, err := s.Status(ctx); err != context.DeadlineExceeded {
			t.Error(err)
		}
		end()
		_, err := s.Status(t.Context())
		must(t, err)
	})
}

// late is a context that has ended when it is asked for the third time. The store asks when
// it admits a call, before it waits and when it has the turn.
type late struct {
	context.Context
	asked int
}

func (*late) Done() <-chan struct{} { return nil }
func (l *late) Err() error {
	if l.asked++; l.asked > 2 {
		return context.Canceled
	}
	return nil
}

// Somebody waits for the turn and leaves in the moment in which they get it. The last reader
// ended before, while the turn was not free. So nobody but the one who leaves can empty the
// log, and no later write does it here.
func TestWhoeverLeavesWithTheTurnEmptiesTheLog(t *testing.T) {
	inBubble(t, func(t *testing.T, s *Store) {
		end, left := stay(t, s, readR), make(chan error, 1)
		tries := watchLog(t, s, nil, func(try int) {
			if try > 1 {
				return
			}
			go func() {
				left <- s.Write(&late{Context: context.Background()}, func(Tx) error {
					t.Error("a call whose caller has left does something")
					return nil
				})
			}()
			synctest.Wait() // It stands in the line.
			end()
		})
		purgeAda(t, s)
		if err := <-left; !errors.Is(err, context.Canceled) {
			t.Error(err)
		}
		noText(t, s)
		if *tries != 2 {
			t.Errorf("%d tries", *tries)
		}
		must(t, s.Close())
	})
}

// Whoever leaves with the turn of the readers has not read, and gives it free.
func TestWhoeverLeavesWithTheTurnToReadGivesItFree(t *testing.T) {
	inBubble(t, func(t *testing.T, s *Store) {
		for _, read := range []func(context.Context, func(View) error) error{s.Read, func(ctx context.Context, fn func(View) error) error { return s.readOn(ctx, s.l, s.listing, fn) }} {
			if err := read(&late{Context: context.Background()}, func(View) error { t.Error("it reads"); return nil }); !errors.Is(err, context.Canceled) {
				t.Error(err)
			}
			must(t, read(t.Context(), func(View) error { return nil }))
		}
		if n := s.readers.Load(); n != 0 {
			t.Errorf("%d readers are left", n)
		}
	})
}

// A reader that fails or stops in the middle is gone too.
func TestAReaderThatFailsIsNotCountedAnyMore(t *testing.T) {
	inBubble(t, func(t *testing.T, s *Store) {
		wrong := errors.New("wrong")
		if err := s.Read(t.Context(), func(View) error { return wrong }); !errors.Is(err, wrong) {
			t.Error(err)
		}
		func() {
			defer func() { _ = recover() }()
			_ = s.Read(t.Context(), func(View) error { panic("stop") })
		}()
		if n := s.readers.Load(); n != 0 {
			t.Errorf("%d readers are left", n)
		}
		purgeAda(t, s)
		noText(t, s)
	})
}

// Close must not take the connection away from a reader that empties the log at its end.
func TestCloseWaitsForAReaderThatEmptiesTheLog(t *testing.T) {
	inBubble(t, func(t *testing.T, s *Store) {
		end, closed := stay(t, s, readR), make(chan error, 1)
		purgeAda(t, s)
		watchLog(t, s, func(try int) {
			if try > 1 {
				return
			}
			go func() { closed <- s.Close() }()
			synctest.Wait()
			if len(closed) > 0 {
				t.Error("the store is closed")
			}
		}, nil)
		end()
		must(t, <-closed)
	})
}

// The check for calls inside calls hears of each way into the store, for as long as it takes.
func TestTheCheckForNestingHearsOfEachCall(t *testing.T) {
	s, real := team(t), Calls
	defer func() { Calls = real }()
	var open []bool
	Calls = func(store any, writes bool) func() {
		if store != any(s) {
			t.Error("another store")
		}
		open = append(open, writes)
		return func() { open = open[:len(open)-1] }
	}
	for i, ways := range []map[string]opener{writers, readers, lists} {
		for name, way := range ways {
			must(t, way(t.Context(), s, func() {
				if len(open) != 1 || open[0] != (i == 0) {
					t.Errorf("%s: %v", name, open)
				}
			}))
			if len(open) != 0 {
				t.Errorf("behind %s: %v", name, open)
			}
		}
	}
}
