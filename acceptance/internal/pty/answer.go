package pty

import (
	"os/exec"
	"strings"
	"syscall"
	"time"
)

// Yes runs cmd at a terminal of its own, answers y to each [y/N] question, and
// returns the screen. It ends a command that takes longer than limit.
func Yes(cmd *exec.Cmd, limit time.Duration) (string, error) {
	master, slave, err := Open()
	if err != nil {
		return "", err
	}
	defer master.Close()
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
	err = cmd.Start()
	slave.Close()
	if err != nil {
		return "", err
	}
	stop := time.AfterFunc(limit, func() { _ = cmd.Process.Kill() })
	defer stop.Stop()
	var screen strings.Builder
	buf := make([]byte, 4096)
	for {
		n, err := master.Read(buf)
		screen.Write(buf[:n])
		if n > 0 && strings.HasSuffix(screen.String(), "[y/N] ") {
			_, _ = master.WriteString("y\n")
		}
		if err != nil { // The command closed its side.
			return screen.String(), cmd.Wait()
		}
	}
}
