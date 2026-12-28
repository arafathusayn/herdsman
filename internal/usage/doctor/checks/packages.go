package checks

import "github.com/arafathusayn/herdsman/internal/usage/doctor"

// Packages knows how a person installs a program on this machine.
type Packages struct {
	OS       string // as GOOS
	LookPath func(name string) (string, error)
}

// managers are the package managers of Linux, how each installs, and what the package
// of secret-tool is called there. The first counts when none is found.
var managers = []struct{ name, install, secretTool string }{
	{"apt-get", "sudo apt-get install", "libsecret-tools"},
	{"dnf", "sudo dnf install", "libsecret"},
	{"zypper", "sudo zypper install", "secret-tool"},
	{"pacman", "sudo pacman -S", "libsecret"},
}

// Install is the command that installs a program.
func (p Packages) Install(program string) string {
	if p.OS == "darwin" {
		return "brew install " + doctor.Command(program)
	}
	use := managers[0]
	for _, m := range managers {
		if _, err := p.LookPath(m.name); err == nil {
			use = m
			break
		}
	}
	if program == "secret-tool" {
		program = use.secretTool
	}
	return use.install + " " + doctor.Command(program)
}
