// Package account says whether a gate may use up the account that runs it. The
// service managers start the daemon with the account's own home, so no scratch
// HOME keeps a gate that installs the service away from a person's daemon.
package account

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Variables are what Disposable and the service manager's commands read from
// the environment.
var Variables = []string{"GITHUB_ACTIONS", "RUNNER_ENVIRONMENT", "XDG_RUNTIME_DIR"}

// The names of the service, for launchd and for systemd.
const (
	Label = "ai.herdsman.daemon"
	Unit  = "herdsman-daemon.service"
)

// Account is one user account and its service manager.
type Account struct {
	GOOS string
	// Home is the home of the account itself, whatever HOME says.
	Home   string
	Getenv func(string) string
	// Query runs a program and returns all it printed.
	Query func(name string, args ...string) (string, error)
}

// Current is the account of this process.
func Current(goos string) (Account, error) {
	u, err := user.Current()
	if err != nil {
		return Account{}, err
	}
	return Account{GOOS: goos, Home: u.HomeDir, Getenv: os.Getenv, Query: query}, nil
}

func query(name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	if err != nil {
		err = fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return string(out), err
}

// PrivateHome is where the daemon of the account keeps its state.
func (a Account) PrivateHome() string { return filepath.Join(a.Home, ".herdsman-private") }

// LockFile is the lock that only one daemon of the account can hold.
func (a Account) LockFile() string { return filepath.Join(a.Home, ".herdsman-daemon.lock") }

// UnitFile is the service's file.
func (a Account) UnitFile() string {
	if a.GOOS == "darwin" {
		return filepath.Join(a.Home, "Library", "LaunchAgents", Label+".plist")
	}
	return filepath.Join(a.Home, ".config", "systemd", "user", Unit)
}

func domain() string { return "gui/" + strconv.Itoa(os.Getuid()) }

// Service is what the service manager knows of the daemon's service.
type Service struct {
	Known   bool // the manager has a service of this name
	Enabled bool // it starts by itself
	PID     int  // the process that it runs, or 0
}

// Service asks the service manager. No answer is an error.
func (a Account) Service() (Service, error) {
	if a.GOOS == "darwin" {
		return a.launchd()
	}
	out, err := a.Query("systemctl", "--user", "show", "-p", "LoadState", "-p", "UnitFileState", "-p", "MainPID", Unit)
	if err != nil {
		return Service{}, err
	}
	load, ok := field(out, "LoadState=")
	if !ok {
		return Service{}, fmt.Errorf("systemctl names no LoadState: %q", out)
	}
	state, _ := field(out, "UnitFileState=")
	pid, _ := field(out, "MainPID=")
	n, _ := strconv.Atoi(pid)
	return Service{Known: load != "not-found", Enabled: state == "enabled", PID: n}, nil
}

func (a Account) launchd() (Service, error) {
	if _, err := a.Query("launchctl", "print", domain()); err != nil {
		return Service{}, err
	}
	off, err := a.Query("launchctl", "print-disabled", domain())
	if err != nil {
		return Service{}, err
	}
	out, err := a.Query("launchctl", "print", domain()+"/"+Label)
	if err != nil {
		if strings.Contains(out, "Could not find service") {
			return Service{}, nil
		}
		return Service{}, err
	}
	pid, _ := field(out, "pid = ")
	n, _ := strconv.Atoi(pid)
	state, _ := field(off, `"`+Label+`" => `)
	return Service{Known: true, Enabled: state != "disabled" && state != "true", PID: n}, nil
}

// field is the rest of the first line that starts with key.
func field(out, key string) (string, bool) {
	for line := range strings.Lines(out) {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), key); ok {
			return strings.TrimSpace(v), true
		}
	}
	return "", false
}

// Disposable refuses every account but a fresh one of a GitHub-hosted runner,
// which is thrown away after the job. Nothing is asked of the service manager
// before the environment has said that this is such a runner.
func (a Account) Disposable() error {
	if a.Getenv("GITHUB_ACTIONS") != "true" || a.Getenv("RUNNER_ENVIRONMENT") != "github-hosted" {
		return errors.New("a gate installs the daemon as a real service of the account that runs it, so it runs only on a GitHub-hosted runner; anywhere else leave it out with: make acceptance LACKS=disposable-account")
	}
	for _, path := range []string{a.PrivateHome(), a.LockFile(), a.UnitFile()} {
		if _, err := os.Lstat(path); err == nil {
			return fmt.Errorf("this account has used herdsman: %s is there", path)
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	s, err := a.Service()
	if err != nil {
		return fmt.Errorf("the service manager of this account does not answer: %w", err)
	}
	if s.Known {
		return errors.New("the service manager of this account has a herdsman service")
	}
	return nil
}
