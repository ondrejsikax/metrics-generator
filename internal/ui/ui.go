// Package ui serves the server-rendered web UI and its embedded static files.
package ui

import (
	"bytes"
	"embed"
	"html/template"
	"io/fs"
	"net/http"

	"github.com/ondrejsikax/metrics-generator/internal/knobs"
	"github.com/ondrejsikax/metrics-generator/internal/preset"
)

//go:embed templates static
var files embed.FS

var tmpl = template.Must(template.ParseFS(files, "templates/*.html"))

type Info struct {
	Instance, Service, Env string
	Version                string
	PrometheusURL          string
}

type group struct {
	knobs.Group
	Specs []knobs.Spec
}

type page struct {
	Info
	Groups  []group
	Presets []preset.Info
}

// Handler serves the index page at / and static files under /static/.
func Handler(info Info, st *knobs.State, presets *preset.Manager) http.Handler {
	static, _ := fs.Sub(files, "static")
	mux := http.NewServeMux()
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(static)))
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		p := page{Info: info, Presets: presets.List()}
		for _, g := range knobs.Groups {
			gr := group{Group: g}
			for _, sp := range st.Specs() {
				if sp.Group == g.Name {
					gr.Specs = append(gr.Specs, sp)
				}
			}
			p.Groups = append(p.Groups, gr)
		}
		var buf bytes.Buffer
		if err := tmpl.ExecuteTemplate(&buf, "index.html", p); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = buf.WriteTo(w)
	})
	return mux
}
