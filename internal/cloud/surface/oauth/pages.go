package oauth

import (
	"bytes"
	"embed"
	"html/template"
	"net/http"
	"strconv"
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

// refusePage writes the refusals of the guard.
func refusePage(w http.ResponseWriter, status int) {
	page, ok := map[int]string{http.StatusUnauthorized: "sign-in-first", http.StatusForbidden: "other"}[status]
	if !ok {
		page = "trouble"
	}
	show(w, status, page, nil)
}

// number says how many there are, as far as one page of a list tells.
func number(n int, more bool, one, many string) string {
	switch {
	case more:
		return "more than " + strconv.Itoa(n) + " " + many
	case n == 1:
		return "1 " + one
	}
	return strconv.Itoa(n) + " " + many
}
