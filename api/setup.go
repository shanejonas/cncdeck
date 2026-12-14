package api

import (
	"database/sql"
	"errors"
	"net/http"

	"cncdeck/carvera"
	"cncdeck/gcode"
)

func (s Server) setupRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /configuration", func(w http.ResponseWriter, r *http.Request) { v, e := s.Machine.Configurations(); respond(w, v, e) })
	mux.HandleFunc("POST /configuration", func(w http.ResponseWriter, r *http.Request) {
		v, e := s.Machine.BackupConfiguration(r.Context())
		respond(w, v, e)
	})
	mux.HandleFunc("GET /configuration/diff", func(w http.ResponseWriter, r *http.Request) {
		v, e := s.Machine.CompareConfiguration(r.URL.Query().Get("before"), r.URL.Query().Get("after"))
		respond(w, v, e)
	})
	mux.HandleFunc("GET /configuration/{id}", func(w http.ResponseWriter, r *http.Request) {
		v, e := s.Machine.Configuration(r.PathValue("id"))
		respond(w, v, e)
	})
	mux.HandleFunc("GET /profile", func(w http.ResponseWriter, r *http.Request) {
		v, e := s.Machine.Profile()
		if errors.Is(e, sql.ErrNoRows) {
			opt := r.URL.Query().Get("optional")
			if opt == "1" || opt == "true" {
				respond(w, nil, nil)
				return
			}
			respond(w, nil, carvera.ErrProfileNotFound)
			return
		}
		respond(w, v, e)
	})
	mux.HandleFunc("POST /profile", func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			ConfigurationID string `json:"configuration_id"`
		}
		if e := decode(w, r, &q); e != nil {
			respond(w, nil, e)
			return
		}
		v, e := s.Machine.SaveProfile(r.Context(), q.ConfigurationID)
		respond(w, v, e)
	})
	mux.HandleFunc("GET /tools", func(w http.ResponseWriter, r *http.Request) {
		v, e := s.Machine.InspectTools(r.Context())
		respond(w, v, e)
	})
	for _, endpoint := range []string{"/tools/check", "/probes/check"} {
		mux.HandleFunc("POST "+endpoint, func(w http.ResponseWriter, r *http.Request) {
			var q carvera.ToolCheckSpec
			if e := decode(w, r, &q); e != nil {
				respond(w, nil, e)
				return
			}
			if endpoint == "/probes/check" && q.ProbeType == "" {
				respond(w, nil, errors.New("probe_type is required"))
				return
			}
			v, e := s.Machine.CheckTools(r.Context(), q)
			respond(w, v, e)
		})
	}
	mux.HandleFunc("POST /input-checks", func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			Input string `json:"input"`
		}
		if e := decode(w, r, &q); e != nil {
			respond(w, nil, e)
			return
		}
		v, e := s.Machine.BeginInputCheck(r.Context(), q.Input)
		respond(w, v, e)
	})
	mux.HandleFunc("GET /input-checks/{id}", func(w http.ResponseWriter, r *http.Request) {
		v, e := s.Machine.Record(r.PathValue("id"))
		if e == nil && v.Kind != "input-check" {
			e = errors.New("not an input check")
		}
		respond(w, v, e)
	})
	mux.HandleFunc("POST /input-checks/{id}/samples", func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			State string `json:"state"`
		}
		if e := decode(w, r, &q); e != nil {
			respond(w, nil, e)
			return
		}
		v, e := s.Machine.SampleInput(r.Context(), r.PathValue("id"), q.State)
		respond(w, v, e)
	})
	for _, endpoint := range []string{"/gcode/inspect", "/gcode/preflight"} {
		mux.HandleFunc("POST "+endpoint, func(w http.ResponseWriter, r *http.Request) {
			b, e := readFile(w, r)
			if e != nil {
				respond(w, nil, e)
				return
			}
			if endpoint == "/gcode/inspect" {
				v, e := gcode.Inspect(b, gcode.Setup{})
				respond(w, v, e)
			} else {
				v, e := s.Machine.Preflight(r.Context(), b)
				respond(w, v, e)
			}
		})
	}
}
