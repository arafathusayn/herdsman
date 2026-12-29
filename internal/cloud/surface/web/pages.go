package web

import (
	"bytes"
	"embed"
	"html/template"
	"net/http"

	"github.com/arafathusayn/herdsman/internal/cloud/people"
)

//go:embed pages
var files embed.FS

var pages = template.Must(template.ParseFS(files, "pages/*.html"))

// show writes a page as a whole or not at all.
func show(w http.ResponseWriter, status int, page string, about any) {
	var text bytes.Buffer
	if err := pages.ExecuteTemplate(&text, page, about); err != nil {
		http.Error(w, "not available now, try again later", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(text.Bytes())
}

func showStyle(w http.ResponseWriter, _ *http.Request, _ people.Subject) {
	text, _ := files.ReadFile("pages/style.css")
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	_, _ = w.Write(text)
}
