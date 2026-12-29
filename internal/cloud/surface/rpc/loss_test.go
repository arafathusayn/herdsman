package rpc_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/sdk/cloud"
)

// slowly sends the first half of an answer, lets something happen, and sends the rest. When
// the guard is to cut it, cut opens as soon as it does.
type slowly struct {
	http.ResponseWriter
	happens func()
	cut     chan struct{}
}

func (w *slowly) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *slowly) SetWriteDeadline(at time.Time) error {
	defer close(w.cut)
	return http.NewResponseController(w.ResponseWriter).SetWriteDeadline(at)
}

func (w *slowly) Write(b []byte) (int, error) {
	n, err := w.ResponseWriter.Write(b[:len(b)/2])
	if err == nil {
		err = http.NewResponseController(w.ResponseWriter).Flush()
	}
	if err != nil {
		return n, err
	}
	w.happens()
	more, err := w.ResponseWriter.Write(b[n:])
	return n + more, err
}

// When somebody leaves a project, the others in it may not read their address any more. That
// holds for an answer that is under way too, and only for those who lose by it.
func TestWhoeverLeavesAProjectIsInNoAnswerUnderWay(t *testing.T) {
	leaves := map[string]func(*site){
		"a removal":             func(s *site) { noError(s.t, s.Remove(s.t.Context(), s.ids["target"])) },
		"the end of a member":   func(s *site) { s.unlink("member_of", "target", "orchard") },
		"the end of an admin":   func(s *site) { s.unlink("admin_of", "lead", "orchard") },
		"the end of a platform": func(s *site) { s.demote("admin") },
	}
	run, wait := together(t)
	defer wait()
	for what, leave := range leaves {
		// The first admin, who loses the platform, is not in a project.
		readers := map[string]bool{"member": true, "outsider": false, "second": false}
		if what == "the end of a platform" {
			readers = map[string]bool{"admin": true, "member": false, "second": false}
		}
		for reader, loses := range readers {
			check := func(s *site, want cloud.Code) {
				s.t.Helper()
				page, err := s.page(reader, 0, "")
				if (err != nil) != loses || (page != nil) == loses || want != "" && loses && cloud.CodeOf(err) != want {
					s.t.Errorf("%v people, %v", len(page.GetPeople()), err)
				}
				// Whoever asks again gets an answer by the rights of now.
				if page, err := s.page(reader, 0, ""); err != nil || len(page.GetPeople()) == 0 {
					s.t.Errorf("asked again: %v people, %v", len(page.GetPeople()), err)
				}
			}
			run(what+", "+reader+" waits for the answer", func(t *testing.T) {
				s := twoAdmins.copy(t)
				s.at(beforeSend, func() { leave(s) })
				check(s, cloud.Unavailable)
			})
			run(what+", "+reader+" has half of it", func(t *testing.T) {
				s := twoAdmins.copy(t)
				inner, first := s.server.Config.Handler, true
				s.server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if !first {
						inner.ServeHTTP(w, r)
						return
					}
					first = false
					cut := make(chan struct{})
					inner.ServeHTTP(&slowly{w, func() {
						leave(s)
						if !loses {
							return
						}
						select {
						case <-cut:
						case <-time.After(10 * time.Second): // only when the guard does not cut it
							t.Error("the answer goes on")
						}
					}, cut}, r)
				})
				check(s, "")
			})
		}
	}
}
