package forms

import (
	"fmt"
	"slices"

	"github.com/arafathusayn/herdsman/internal/tui/components"
)

// WebServer is one server that the web app can show, and whether it answers.
type WebServer struct{ Backend, State string }

// WebDefaults lists the servers, the recommended one first.
type WebDefaults struct {
	Common
	Servers []WebServer
	// Args are the arguments that the command was given.
	Args []string
}

// Web asks which server the web app shows. It starts only a server on this
// machine, so it has no plan screen.
func Web(d WebDefaults) Spec {
	options := make([]string, len(d.Servers))
	for i, s := range d.Servers {
		note := ""
		if i == 0 {
			note = "(recommended)"
		}
		options[i] = fmt.Sprintf("%-10s  %-13s  %s", s.Backend, note, s.State)
	}
	form := components.NewForm("herdsman web", d.Style, components.Entry{
		Field: components.NewSelect("Which server should herdsman web use?", options, 0),
	})
	return Spec{Form: form, Args: func(v []any) []string {
		picked, _ := v[0].(string)
		at := max(slices.Index(options, picked), 0)
		return append([]string{"web", "--backend", d.Servers[at].Backend}, d.Args...)
	}}
}
