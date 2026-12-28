package coreview

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"time"

	"github.com/arafathusayn/herdsman/internal/hc"
	"github.com/arafathusayn/herdsman/internal/herdr"
	"github.com/arafathusayn/herdsman/internal/runtime/core"
	"github.com/arafathusayn/herdsman/internal/secrets"
	hsys "github.com/arafathusayn/herdsman/internal/sys"
)

type dropSignalsKey struct{}
type finishExitKey struct{}

// WithSignalDrop makes Run ignore INT, TERM and HUP while drop reports true.
// A watchdog exit uses it so the exit code stays its own.
func WithSignalDrop(ctx context.Context, drop func() bool) context.Context {
	return context.WithValue(ctx, dropSignalsKey{}, drop)
}

// WithFinish makes Run call finish after restoring the terminal and writing
// the helper state, right before it ends the process by the signal. A finish
// that waits for a watchdog exit lets exit 76 win; a normal one returns.
func WithFinish(ctx context.Context, finish func()) context.Context {
	return context.WithValue(ctx, finishExitKey{}, finish)
}

// helperPane verifies both the immutable TUI terminal and its foreground
// process ancestry. Moving a pane is fine; replacing its helper is not.
func helperPane(ctx context.Context, c *herdr.Client, e Entry, pid int) (herdr.Pane, error) {
	pane, err := findPane(ctx, c, e)
	if err != nil {
		return pane, err
	}
	var r struct {
		Info struct {
			Foreground []struct {
				PID int `json:"pid"`
			} `json:"foreground_processes"`
		} `json:"process_info"`
	}
	if err := c.Call(ctx, "pane.process_info", map[string]any{"pane_id": pane.ID}, &r); err != nil {
		return pane, err
	}
	for _, p := range r.Info.Foreground {
		for n, id := 0, p.PID; n < 8 && id > 1; n++ {
			if id == pid {
				return pane, nil
			}
			id, err = (core.SystemProcs{}).Parent(id)
			if err != nil {
				break
			}
		}
	}
	return pane, errors.New("mirror helper no longer owns its foreground process")
}

func prove(ctx context.Context, e Entry) error {
	c, err := hc.Dial(ctx, e.CoreSocket, hc.Options{ExpectCore: e.Execution.EndpointID, ConnectTimeout: 2 * time.Second})
	if err != nil {
		return err
	}
	defer c.Close()
	_, ok, err := core.Proven(ctx, c, core.SystemProcs{}, e.Execution)
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("core execution identity changed")
	}
	return nil
}

// attachEnd is how long an attach program that is asked to end has before it
// is killed. A variable so that a test can tell the two apart.
var attachEnd = 2 * time.Second

// Run attaches only to the recorded core/address after proving its process.
// Display reports have a short native TTL: daemon death, helper death, core
// loss and reporting failures all expire without a lifecycle override.
//
// A signal ends the attach program, puts the terminal back and then ends this
// process as that signal does; a second one kills the attach program at once.
func Run(ctx context.Context, path string, stdin io.Reader, stdout, stderr io.Writer) error {
	var e Entry
	if err := read(path, &e); err != nil {
		return err
	}
	if e.Terminal == "" || e.Execution.ID == "" {
		return errors.New("incomplete mirror binding")
	}
	ev, err := core.Evidence(core.SystemProcs{}, os.Getpid())
	if err != nil {
		return err
	}
	state := helperState{Evidence: ev}
	var old helperState
	if read(path+".helper", &old) == nil {
		if alive, _ := core.Alive(core.SystemProcs{}, old.Evidence); alive {
			return errors.New("mirror already has a live helper")
		}
		state.Seq = old.Seq
	}
	if err := write(path+".helper", state); err != nil {
		return err
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	dropSignals, _ := ctx.Value(dropSignalsKey{}).(func() bool)
	finish, _ := ctx.Value(finishExitKey{}).(func())
	sigs := make(chan os.Signal, 4)
	hsys.Notify(sigs, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(sigs)
	signaled, again := make(chan os.Signal, 1), make(chan struct{})
	watchDone := make(chan struct{})
	defer close(watchDone)
	go func() {
		for {
			select {
			case s := <-sigs:
				if dropSignals != nil && dropSignals() {
					continue
				}
				signaled <- s
				cancel()
				for {
					select {
					case <-sigs:
						if dropSignals != nil && dropSignals() {
							continue
						}
						close(again)
						return
					case <-watchDone:
						return
					}
				}
			case <-watchDone:
				return
			}
		}
	}()
	pendingSignal := func() os.Signal {
		select {
		case s := <-signaled:
			return s
		default:
			return nil
		}
	}
	var output copies
	restore := func() {}
	if f, ok := stdin.(*os.File); ok && hsys.IsTerminal(int(f.Fd())) {
		mode, err := hsys.SaveMode(int(f.Fd()))
		if err != nil {
			return err
		}
		restore = func() { _ = mode.Restore() }
	}
	defer func() {
		restore()
		if sig := pendingSignal(); sig != nil {
			_ = write(path+".helper", state)
			if finish != nil {
				finish()
			}
			secrets.CloseForExit(output.drain, stdout, stderr)
			endBySignal(sig)
			return
		}
		state.Detached = true
		_ = write(path+".helper", state)
	}()
	c := herdr.New(e.Socket)
	check := func() error {
		var lease heartbeat
		if err := read(path+".lease", &lease); err != nil {
			return err
		}
		if time.Now().After(lease.Until) {
			return errors.New("mirror daemon lease expired")
		}
		if err := prove(runCtx, e); err != nil {
			return err
		}
		pane, err := helperPane(runCtx, c, e, os.Getpid())
		if err != nil {
			return err
		}
		state.Seq++
		if err := write(path+".helper", state); err != nil {
			return err
		}
		// Metadata is display-only, never agent.report_session or native identity.
		// No lifecycle override survives the helper's lease or crash.
		title := fmt.Sprintf("%s · %s · %s", e.Execution.Agent, lease.State, e.Execution.HarnessKind)
		return c.Call(runCtx, "pane.report_metadata", map[string]any{"pane_id": pane.ID, "source": "herdsman-core-view", "seq": state.Seq, "title": title, "display_agent": "core: " + e.Execution.HarnessKind, "ttl_ms": 3000}, nil)
	}
	for attempt := 0; attempt < 3; attempt++ {
		checkCtx, cancel := context.WithTimeout(runCtx, 3*time.Second)
		err := prove(checkCtx, e)
		cancel()
		if err != nil {
			return err
		}
		binary := e.CoreBinary
		if binary == "" {
			binary = "hc"
		}
		attachCtx, stop := context.WithCancel(runCtx)
		cmd := exec.CommandContext(attachCtx, binary, "attach", e.Execution.TerminalAddress)
		cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
		cmd.WaitDelay = attachEnd
		cmd.Env = append(cleanEnv(os.Environ(), e.Socket), "HC_SOCKET="+e.CoreSocket)
		cmd.Stdin = stdin
		if err := output.start(cmd, stdout, stderr); err != nil {
			stop()
			return err
		}
		ended := make(chan error, 1)
		go func() { ended <- cmd.Wait() }()
		end := func() {
			stop()
			select {
			case <-ended:
			case <-again: // a second signal waits for no attach program
				_ = cmd.Process.Kill()
				<-ended
			}
		}
		tick := time.NewTicker(time.Second)
		var result error
	wait:
		for {
			select {
			case result = <-ended:
				break wait
			case <-runCtx.Done():
				end()
				result = runCtx.Err()
				break wait
			case <-tick.C:
				if err := check(); err != nil {
					end()
					result = err
					break wait
				}
			}
		}
		tick.Stop()
		stop()
		restore()
		output.end()
		output.wait(runCtx)
		if result == nil {
			return nil
		} // user detach is sticky, never an automatic reattach
		if runCtx.Err() != nil {
			return runCtx.Err()
		}
		if err := check(); err != nil {
			return err
		}
		timer := time.NewTimer(time.Duration(attempt+1) * time.Second)
		select {
		case <-runCtx.Done():
			timer.Stop()
			return runCtx.Err()
		case <-timer.C:
		}
	}
	return errors.New("mirror attachment failed after three attempts; runtime show may retry")
}

// copies are the outputs of the attach program on their way to a stream that
// is no file. The program is waited for apart from them, so that a reader that
// takes nothing doesn't hold up its end.
type copies []*outputCopy

type outputCopy struct {
	to    io.Writer
	from  *os.File
	ended chan struct{} // closed when the program has ended
	done  chan struct{}
	// What is still read after that. The program's own output is in the pipe by
	// then, so this only limits a child that it left behind.
	wait  time.Duration
	bytes int
}

// leftBytes is more than a pipe holds.
const leftBytes = 1 << 20

// Read counts only the time that it waits for output, not the time that a slow
// reader takes to accept it.
func (o *outputCopy) Read(p []byte) (int, error) {
	select {
	case <-o.ended:
	default:
		return o.from.Read(p)
	}
	if o.bytes <= 0 {
		return 0, io.EOF
	}
	start := time.Now()
	_ = o.from.SetReadDeadline(start.Add(o.wait))
	n, err := o.from.Read(p)
	o.wait -= time.Since(start)
	o.bytes -= n
	return n, err
}

// end says that the program has ended, also to a read that waits already.
func (c copies) end() {
	for _, one := range c {
		close(one.ended)
		_ = one.from.SetReadDeadline(time.Now().Add(attachEnd))
	}
}

// start starts cmd with these outputs.
func (c *copies) start(cmd *exec.Cmd, stdout, stderr io.Writer) error {
	*c = nil
	var ours, theirs []*os.File
	closeAll := func(files []*os.File) {
		for _, f := range files {
			_ = f.Close()
		}
	}
	defer func() { closeAll(theirs) }() // the program has its own by then
	for _, o := range []struct {
		to   io.Writer
		into *io.Writer
	}{{stdout, &cmd.Stdout}, {stderr, &cmd.Stderr}} {
		if _, ok := o.to.(*os.File); ok || o.to == nil {
			*o.into = o.to
			continue
		}
		r, w, err := os.Pipe()
		if err != nil {
			closeAll(ours)
			return err
		}
		ours, theirs = append(ours, r), append(theirs, w)
		*o.into = w
		*c = append(*c, &outputCopy{
			to: o.to, from: r, ended: make(chan struct{}), done: make(chan struct{}),
			wait: attachEnd, bytes: leftBytes,
		})
	}
	if err := cmd.Start(); err != nil {
		closeAll(ours)
		*c = nil
		return err
	}
	for _, one := range *c {
		go func() {
			_, _ = io.Copy(one.to, one)
			_ = one.from.Close()
			close(one.done)
		}()
	}
	return nil
}

// wait waits for all of the output, or for the end of ctx. It comes after end.
func (c copies) wait(ctx context.Context) {
	for _, one := range c {
		select {
		case <-one.done:
		case <-ctx.Done():
		}
	}
}

// drain waits for all of the output to w.
func (c copies) drain(w io.Writer) {
	for _, one := range c {
		if one.to == w {
			<-one.done
		}
	}
}

// endBySignal ends the helper by sig so that its parent sees that signal as
// the exit status. It sleeps before os.Exit because the signal may arrive late
// or be ignored.
func endBySignal(sig os.Signal) {
	s, ok := sig.(syscall.Signal)
	if !ok {
		os.Exit(1)
	}
	signal.Reset(sig)
	_ = syscall.Kill(os.Getpid(), s)
	time.Sleep(time.Second)
	os.Exit(128 + int(s))
}
