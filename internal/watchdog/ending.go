package watchdog

import (
	"fmt"
	"sync"
	"sync/atomic"
	"time"
)

// ExitWatchdog is the exit code of a command that the watchdog ended.
const ExitWatchdog = 76

const (
	// defaultLimit is how long a command has to end after the decision.
	defaultLimit = 10 * time.Second
	// noticeWait is how long the last line may hold up the hard end.
	noticeWait = 250 * time.Millisecond
	// logWait is how long a reader of stderr may hold up an end.
	logWait = time.Second
)

const (
	running int32 = iota
	ending        // the watchdog decided to end the command
	settled       // the command ended by itself; no decision any more
)

// exiter ends a command after one decision. The hard limit starts first and
// depends on nothing else, so that no later step can hold it up.
type exiter struct {
	command string
	limit   time.Duration
	clk     clock
	// stop asks the command to end.
	stop func()
	// reported waits until the flag and the warnings are written.
	reported func()
	// exit closes the output and ends the process; kill ends it at once.
	exit, kill func(int)
	// say writes a line. It may block.
	say func(string)

	state       atomic.Int32
	doneOnce    sync.Once
	commandDone chan struct{} // closed when the command has ended its work
	exited      chan struct{} // closed when exit returned, which only a test sees
}

// decide starts the end, once. It is false when the command has ended already.
func (e *exiter) decide() bool {
	if !e.state.CompareAndSwap(running, ending) {
		return false
	}
	go e.cutOff(e.clk.After(e.limit))
	go func() {
		if e.stop != nil {
			e.stop()
		}
	}()
	go func() {
		<-e.commandDone
		e.reported()
		e.exit(ExitWatchdog)
		close(e.exited)
	}()
	return true
}

func (e *exiter) decided() bool { return e.state.Load() == ending }

// finish says that the command has ended its work, and waits for the exit.
func (e *exiter) finish() {
	e.doneOnce.Do(func() { close(e.commandDone) })
	<-e.exited
}

// cutOff ends the process at the limit, whatever still runs or blocks.
func (e *exiter) cutOff(limit <-chan time.Time) {
	select {
	case <-limit:
	case <-e.exited:
		return
	}
	said := make(chan struct{})
	go func() {
		e.say(fmt.Sprintf("herdsman watchdog: %s did not end within %s and was cut off (exit code %d)\n", e.command, e.limit, ExitWatchdog))
		close(said)
	}()
	select {
	case <-said:
	case <-time.After(noticeWait):
	}
	e.kill(ExitWatchdog)
}
