package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"cncdeck/carvera"
	"cncdeck/workspace"
)

func (s Server) machiningRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /machining/manual/jog/stream", func(w http.ResponseWriter, r *http.Request) {
		respond(w, s.Machine.ContinuousJogState(), nil)
	})
	mux.HandleFunc("POST /machining/manual/jog/stream", func(w http.ResponseWriter, r *http.Request) {
		var q carvera.ContinuousJogRequest
		if err := decode(w, r, &q); err != nil {
			respond(w, nil, err)
			return
		}
		v, err := s.Machine.ContinuousJog(r.Context(), q)
		respond(w, v, err)
	})
	mux.HandleFunc("POST /machining/manual/jog/stop", func(w http.ResponseWriter, r *http.Request) {
		respond(w, s.Machine.StopContinuousJog(r.Context()), nil)
	})
	mux.HandleFunc("POST /machining/manual/{action}", func(w http.ResponseWriter, r *http.Request) {
		var q carvera.ManualRequest
		if err := decode(w, r, &q); err != nil {
			respond(w, nil, err)
			return
		}
		rec, err := s.Machine.Manual(r.Context(), r.PathValue("action"), q, r.Header.Get("Idempotency-Key"))
		accepted(w, rec, err)
	})
	mux.HandleFunc("GET /machining/setup", func(w http.ResponseWriter, r *http.Request) {
		records, err := s.Machine.StockRecords()
		if err != nil {
			respond(w, nil, err)
			return
		}
		setup, err := s.Machine.Workspace()
		if err != nil {
			respond(w, nil, err)
			return
		}
		probedOrigins, err := s.Machine.ProbedOrigins()
		if err != nil {
			respond(w, nil, err)
			return
		}
		stockAngle, err := s.Machine.LatestStockAngle()
		if err != nil {
			respond(w, nil, err)
			return
		}
		activeWCS := s.Machine.ActiveWCS()
		if activeWCS == "" {
			var latestOrigin carvera.ProbedWCSOrigin
			for _, po := range probedOrigins {
				if po.CurrentSession && (latestOrigin.LastRecordID == "" || po.UpdatedAt.After(latestOrigin.UpdatedAt)) {
					latestOrigin = po
				}
			}
			if latestOrigin.WCS != "" {
				activeWCS = latestOrigin.WCS
			} else if records["origin"] != nil && records["origin"].State == "completed" {
				activeWCS = "G54"
			}
		}
		hasProbedOrigin := (records["origin"] != nil && records["origin"].State == "completed") ||
			(records["measurement"] != nil && records["measurement"].State == "completed")
		if !hasProbedOrigin && activeWCS != "" {
			if _, ok := probedOrigins[activeWCS]; ok {
				hasProbedOrigin = true
			}
		}
		if !hasProbedOrigin {
			if _, ok := probedOrigins["G54"]; ok {
				hasProbedOrigin = true
			}
		}
		var resolvedPlate *carvera.ResolvedPlateTransform
		var resolvedWorkOrigin *workspace.Pose
		if pt, ok := s.Machine.ResolvedPlateTransform(); ok {
			resolvedPlate = &pt
			if hasProbedOrigin {
				if simSetup, simErr := s.Machine.WorkspaceForSimulation(); simErr == nil && simSetup.WorkOrigin != (workspace.Pose{}) {
					wo := simSetup.WorkOrigin
					resolvedWorkOrigin = &wo
				}
			}
		}
		respond(w, map[string]any{
			"workspace_revision":       setup.Revision,
			"measurement":              records["measurement"],
			"origin":                   records["origin"],
			"cutter":                   records["cutter"],
			"can_apply_origin":         s.Machine.CanApplyStockOrigin(records["measurement"]),
			"active_wcs":               activeWCS,
			"probed_origins":           probedOrigins,
			"stock_angle":              stockAngle,
			"resolved_plate_transform": resolvedPlate,
			"resolved_work_origin":     resolvedWorkOrigin,
		}, nil)
	})
	mux.HandleFunc("POST /machining/stock/replace", func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			Revision int `json:"revision"`
		}
		if e := decode(w, r, &q); e != nil {
			respond(w, nil, e)
			return
		}
		v, e := s.Machine.ReplaceStock(q.Revision)
		respond(w, v, e)
	})
	mux.HandleFunc("POST /machining/stock/review", func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			Revision int      `json:"revision"`
			YBuffer  *float64 `json:"y_buffer_mm"`
		}
		if e := decode(w, r, &q); e != nil {
			respond(w, nil, e)
			return
		}
		if q.YBuffer != nil {
			v, e := s.Machine.ReviewStockWithBuffer(r.Context(), q.Revision, *q.YBuffer)
			respond(w, v, e)
			return
		}
		v, e := s.Machine.ReviewStock(r.Context(), q.Revision)
		respond(w, v, e)
	})
	for _, action := range []string{"probe", "set-origin"} {
		mux.HandleFunc("POST /machining/stock/"+action, func(w http.ResponseWriter, r *http.Request) {
			var q struct {
				ID        string `json:"id"`
				Confirmed bool   `json:"confirmed"`
			}
			if e := decode(w, r, &q); e != nil {
				respond(w, nil, e)
				return
			}
			if action == "probe" {
				v, e := s.Machine.MeasureStock(r.Context(), q.ID, q.Confirmed)
				respond(w, v, e)
			} else {
				v, e := s.Machine.ApplyStockOrigin(r.Context(), q.ID, q.Confirmed)
				respond(w, v, e)
			}
		})
	}
	for path, prepare := range map[string]func(context.Context, int, bool) (carvera.Record, error){
		"/machining/cutter":          s.Machine.PrepareTool,
		"/machining/tools/calibrate": s.Machine.CalibrateTool,
	} {
		mux.HandleFunc("POST "+path, func(w http.ResponseWriter, r *http.Request) {
			var q struct {
				Tool      *int `json:"tool"`
				Confirmed bool `json:"confirmed"`
			}
			if err := decode(w, r, &q); err != nil {
				respond(w, nil, err)
				return
			}
			if q.Tool == nil {
				respond(w, nil, errors.New("select a tool"))
				return
			}
			v, err := prepare(r.Context(), *q.Tool, q.Confirmed)
			accepted(w, v, err)
		})
	}
	mux.HandleFunc("POST /machining/probe-tool", func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			Confirmed bool `json:"confirmed"`
		}
		if e := decode(w, r, &q); e != nil {
			respond(w, nil, e)
			return
		}
		v, e := s.Machine.PrepareTool(r.Context(), 999990, q.Confirmed)
		accepted(w, v, e)
	})
	mux.HandleFunc("POST /machining/cutter/continue", func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			Confirmed bool `json:"confirmed"`
		}
		if e := decode(w, r, &q); e != nil {
			respond(w, nil, e)
			return
		}
		v, e := s.Machine.ConfirmCutter(r.Context(), q.Confirmed)
		respond(w, v, e)
	})
	mux.HandleFunc("POST /machining/jobs/{id}/review", func(w http.ResponseWriter, r *http.Request) {
		var opts carvera.JobReviewOptions
		if r.Body != nil {
			bodyBytes, readErr := io.ReadAll(http.MaxBytesReader(w, r.Body, 64*1024))
			if readErr != nil {
				respond(w, nil, readErr)
				return
			}
			if len(bytes.TrimSpace(bodyBytes)) > 0 {
				dec := json.NewDecoder(bytes.NewReader(bodyBytes))
				dec.DisallowUnknownFields()
				if err := dec.Decode(&opts); err != nil {
					respond(w, nil, err)
					return
				}
				var trailing any
				if err := dec.Decode(&trailing); err != io.EOF {
					respond(w, nil, errors.New("expected exactly one JSON object"))
					return
				}
			}
		}
		v, e := s.Machine.ReviewJob(r.Context(), r.PathValue("id"), opts)
		respond(w, v, e)
	})
	mux.HandleFunc("POST /machining/jobs/{id}/start", func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			Review    string `json:"review_id"`
			Confirmed bool   `json:"confirmed"`
		}
		if e := decode(w, r, &q); e != nil {
			respond(w, nil, e)
			return
		}
		v, e := s.Machine.StartReviewedJob(r.PathValue("id"), r.Header.Get("Idempotency-Key"), q.Review, q.Confirmed)
		accepted(w, v, e)
	})
}
