package sqlite

import (
	"context"
	"time"
)

// longestWait is how long a call waits for its turn at one connection. An answer may take 60
// seconds, so whoever waits in vain still hears that it can work later.
const longestWait = 30 * time.Second

// mostTries is how often one call tries to empty the log. The first try can meet a reader from
// before, and the second one that began meanwhile. A third is to spare. Behind that something
// else keeps the log, such as a reader of another process, and the next call tries again.
const mostTries = 3

// turn lets one caller at a time use a connection.
type turn chan struct{}

func newTurn() turn { return make(turn, 1) }

// take waits for the turn, and gives the error of ctx when that ends first, or ErrBusy after
// the limit. Both can happen at once: whoever has the turn then, and no time left, gives it
// free with release and has done nothing.
func (t turn) take(ctx context.Context, limit time.Duration, release func()) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !t.try() {
		timer := time.NewTimer(limit)
		defer timer.Stop()
		select {
		case t <- struct{}{}:
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return ErrBusy
		}
	}
	err := ctx.Err()
	if err != nil {
		release()
	}
	return err
}

// try takes the turn if nobody has it.
func (t turn) try() bool {
	select {
	case t <- struct{}{}:
		return true
	default:
		return false
	}
}

func (t turn) release() { <-t }

// endWrite empties the log and gives the turn of the writers free. Whoever has that turn ends
// it here, or purged text could stay in the log behind the last reader.
//
// The last reader does not wait for the turn. It counts itself in quiet and then tries to take
// it. So either it gets the turn, or its number is seen here and the log is emptied once more.
// While somebody reads that would be in vain, and the end of that reader comes by here too.
//
// Behind an error and behind the last of mostTries it is not emptied once more. A last reader
// that ended in that moment is missed then, and the text waits for the next call to the store.
// In the server that is at the latest the check of its health, which reads every 10 seconds.
func (s *Store) endWrite() {
	for try := 1; ; try++ {
		quiet := s.quiet.Load()
		err := s.emptyLog()
		s.writing.release()
		if err != nil || try == mostTries || s.quiet.Load() == quiet || s.readers.Load() > 0 || !s.oldLog.Load() || !s.writing.try() {
			return
		}
	}
}

// readerEnded empties the log that readers have kept from a purge, when this was the last one.
func (s *Store) readerEnded() {
	if s.readers.Add(-1) > 0 {
		return
	}
	s.quiet.Add(1)
	if s.oldLog.Load() && s.writing.try() {
		s.endWrite()
	}
}
