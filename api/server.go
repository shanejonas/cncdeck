// Package api adapts the machine API to HTTP and server-sent events.
package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"cncdeck/carvera"
	"cncdeck/firmware"
)

type Server struct {
	Machine           *carvera.Controller
	Token             string
	DisableWeb        bool
	CameraSnapshotURL string
	// AllowedHosts is set by the daemon for loopback listeners to reject DNS
	// rebinding. Network listeners may use their network name.
	AllowedHosts []string
}

func (s Server) Handler() http.Handler {
	mux := http.NewServeMux()
	if !s.DisableWeb {
		s.webRoutes(mux)
	}
	s.setupRoutes(mux)
	s.workspaceRoutes(mux)
	s.machiningRoutes(mux)
	s.audioRoutes(mux)
	s.agenticRoutes(mux)
	s.pillarRoutes(mux)
	s.moonshotRoutes(mux)
	s.registerTwinRoutes(mux)
	mux.HandleFunc("GET /firmware/updates", func(w http.ResponseWriter, r *http.Request) {
		v, e := s.Machine.CheckFirmware(r.Context(), firmware.Source(r.URL.Query().Get("source")))
		respond(w, v, e)
	})
	mux.HandleFunc("GET /firmware/operations", func(w http.ResponseWriter, r *http.Request) { v, e := s.Machine.FirmwareOperations(); respond(w, v, e) })
	mux.HandleFunc("POST /firmware/downloads", func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			Source  firmware.Source `json:"source"`
			Version string          `json:"version"`
		}
		if e := decode(w, r, &q); e != nil {
			respond(w, nil, e)
			return
		}
		v, e := s.Machine.DownloadFirmware(r.Context(), q.Source, q.Version)
		respond(w, v, e)
	})
	mux.HandleFunc("POST /firmware/installations", func(w http.ResponseWriter, r *http.Request) {
		var q carvera.FirmwareInstall
		if e := decode(w, r, &q); e != nil {
			respond(w, nil, e)
			return
		}
		v, e := s.Machine.InstallFirmware(r.Context(), q, r.Header.Get("Idempotency-Key"))
		accepted(w, v, e)
	})
	mux.HandleFunc("POST /firmware/installations/{id}/verify", func(w http.ResponseWriter, r *http.Request) {
		v, e := s.Machine.VerifyFirmware(r.Context(), r.PathValue("id"))
		respond(w, v, e)
	})
	mux.HandleFunc("GET /readiness", func(w http.ResponseWriter, r *http.Request) {
		v, e := s.Machine.Readiness(r.Context())
		respond(w, v, e)
	})
	mux.HandleFunc("POST /motion/arm", func(w http.ResponseWriter, r *http.Request) {
		v, e := s.Machine.ArmMotion(r.Context())
		respond(w, v, e)
	})
	mux.HandleFunc("GET /motion/home/plan", func(w http.ResponseWriter, r *http.Request) { respond(w, carvera.PlanHome(), nil) })
	mux.HandleFunc("POST /motion/home", func(w http.ResponseWriter, r *http.Request) {
		v, e := s.Machine.Home(r.Context(), r.Header.Get("Idempotency-Key"))
		accepted(w, v, e)
	})
	for _, endpoint := range []string{"/motion/move", "/motion/move/plan"} {
		mux.HandleFunc("POST "+endpoint, func(w http.ResponseWriter, r *http.Request) {
			var q carvera.MoveSpec
			if e := decode(w, r, &q); e != nil {
				respond(w, nil, e)
				return
			}
			if r.URL.Path == "/motion/move/plan" {
				v, e := s.Machine.PreviewMove(r.Context(), q)
				respond(w, v, e)
				return
			}
			v, e := s.Machine.Move(r.Context(), q, r.Header.Get("Idempotency-Key"))
			accepted(w, v, e)
		})
	}
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("refresh") == "true" {
			v, e := s.Machine.Refresh(r.Context())
			respond(w, v, e)
			return
		}
		respond(w, s.Machine.Status(), nil)
	})
	mux.HandleFunc("GET /identity", func(w http.ResponseWriter, r *http.Request) {
		if s.Machine.IsBusy() {
			respond(w, nil, carvera.ErrBusy)
			return
		}
		v, e := s.Machine.Identity(r.Context())
		respond(w, v, e)
	})
	mux.HandleFunc("GET /diagnostic", func(w http.ResponseWriter, r *http.Request) {
		if s.Machine.IsBusy() {
			respond(w, nil, carvera.ErrBusy)
			return
		}
		v, e := s.Machine.Diagnostic(r.Context())
		respond(w, map[string]string{"raw": v}, e)
	})
	mux.HandleFunc("GET /events", s.events)
	mux.HandleFunc("GET /files", func(w http.ResponseWriter, r *http.Request) {
		v, e := s.Machine.ListFiles(r.Context())
		respond(w, v, e)
	})
	mux.HandleFunc("POST /files", func(w http.ResponseWriter, r *http.Request) {
		data, e := readFile(w, r)
		if e != nil {
			respond(w, nil, e)
			return
		}
		v, e := s.Machine.Upload(r.Context(), r.URL.Query().Get("name"), data)
		respond(w, v, e)
	})
	mux.HandleFunc("GET /files/content", func(w http.ResponseWriter, r *http.Request) {
		v, e := s.Machine.Download(r.Context(), r.URL.Query().Get("path"))
		if e != nil {
			respond(w, nil, e)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Write(v)
	})
	mux.HandleFunc("DELETE /files", func(w http.ResponseWriter, r *http.Request) {
		e := s.Machine.Delete(r.Context(), r.URL.Query().Get("path"))
		respond(w, map[string]bool{"deleted": e == nil}, e)
	})
	mux.HandleFunc("GET /jobs", func(w http.ResponseWriter, r *http.Request) { v, e := s.Machine.Jobs(); respond(w, v, e) })
	mux.HandleFunc("POST /jobs", func(w http.ResponseWriter, r *http.Request) {
		data, e := readFile(w, r)
		if e != nil {
			respond(w, nil, e)
			return
		}
		var opts []carvera.PrepareOptions
		srcID := strings.TrimSpace(r.URL.Query().Get("restart_source_job_id"))
		targetLineStr := strings.TrimSpace(r.URL.Query().Get("restart_target_line"))
		if srcID != "" || targetLineStr != "" {
			var targetLine int
			if targetLineStr != "" {
				n, convErr := strconv.Atoi(targetLineStr)
				if convErr != nil || n < 1 {
					respond(w, nil, errors.New("restart_target_line must be a positive integer"))
					return
				}
				targetLine = n
			}
			opts = append(opts, carvera.PrepareOptions{
				RestartSourceJobID: srcID,
				RestartTargetLine:  targetLine,
			})
		}
		v, e := s.Machine.Prepare(r.Context(), r.URL.Query().Get("name"), data, r.Header.Get("Idempotency-Key"), opts...)
		accepted(w, v, e)
	})
	mux.HandleFunc("GET /jobs/{id}", func(w http.ResponseWriter, r *http.Request) {
		v, e := s.Machine.Record(r.PathValue("id"))
		if e == nil && v.Kind != "job" {
			e = sql.ErrNoRows
		}
		respond(w, v, e)
	})
	mux.HandleFunc("GET /jobs/{id}/program", func(w http.ResponseWriter, r *http.Request) {
		job, data, e := s.Machine.JobProgram(r.Context(), r.PathValue("id"))
		if e != nil {
			respond(w, nil, e)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		if job.Name != "" {
			w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", job.Name))
		}
		w.Write(data)
	})
	mux.HandleFunc("DELETE /jobs/{id}", func(w http.ResponseWriter, r *http.Request) {
		e := s.Machine.DeleteJob(r.Context(), r.PathValue("id"))
		respond(w, map[string]bool{"deleted": e == nil}, e)
	})
	mux.HandleFunc("POST /jobs/{id}/{action}", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("action") == "start" {
			v, e := s.Machine.StartJob(r.Context(), r.PathValue("id"), r.Header.Get("Idempotency-Key"))
			accepted(w, v, e)
			return
		}
		v, e := s.Machine.JobAction(r.Context(), r.PathValue("id"), r.PathValue("action"))
		respond(w, v, e)
	})
	mux.HandleFunc("POST /control/{action}", func(w http.ResponseWriter, r *http.Request) {
		v, e := s.Machine.Control(r.Context(), r.PathValue("action"))
		respond(w, v, e)
	})
	mux.HandleFunc("POST /commands", func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			Command string `json:"command"`
		}
		if e := decode(w, r, &q); e != nil {
			respond(w, nil, e)
			return
		}
		v, e := s.Machine.Command(r.Context(), q.Command)
		respond(w, v, e)
	})
	mux.HandleFunc("POST /probes/plan", func(w http.ResponseWriter, r *http.Request) {
		var q carvera.ProbeSpec
		if e := decode(w, r, &q); e != nil {
			respond(w, nil, e)
			return
		}
		v, e := carvera.PlanProbe(q)
		respond(w, v, e)
	})
	mux.HandleFunc("POST /probes", func(w http.ResponseWriter, r *http.Request) {
		var q carvera.ProbeSpec
		if e := decode(w, r, &q); e != nil {
			respond(w, nil, e)
			return
		}
		v, e := s.Machine.Probe(r.Context(), q, r.Header.Get("Idempotency-Key"))
		accepted(w, v, e)
	})
	mux.HandleFunc("GET /operations/{id}", func(w http.ResponseWriter, r *http.Request) {
		v, e := s.Machine.Record(r.PathValue("id"))
		if e == nil && v.Kind == "job" {
			respond(w, nil, sql.ErrNoRows)
			return
		}
		if e != nil {
			respond(w, nil, e)
			return
		}
		respond(w, v, nil)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.authorizeHTTP(w, r) {
			return
		}
		mux.ServeHTTP(w, r)
	})
}
func readFile(w http.ResponseWriter, r *http.Request) ([]byte, error) {
	return io.ReadAll(http.MaxBytesReader(w, r.Body, carvera.MaxFileBytes))
}
func decode(w http.ResponseWriter, r *http.Request, v any) error {
	return decodeMax(w, r, v, 64*1024)
}
func decodeMax(w http.ResponseWriter, r *http.Request, v any, limit int64) error {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	dec.DisallowUnknownFields()
	if e := dec.Decode(v); e != nil {
		return e
	}
	var trailing any
	if e := dec.Decode(&trailing); e != io.EOF {
		return errors.New("expected exactly one JSON object")
	}
	return nil
}
func respond(w http.ResponseWriter, v any, err error) {
	w.Header().Set("Content-Type", "application/json")
	code := http.StatusOK
	if err != nil {
		code = http.StatusBadRequest
		switch {
		case errors.Is(err, carvera.ErrForbidden):
			code = http.StatusForbidden
		case errors.Is(err, carvera.ErrBusy),
			errors.Is(err, carvera.ErrHalted),
			errors.Is(err, carvera.ErrProposalExpired),
			errors.Is(err, carvera.ErrProposalDecided):
			code = http.StatusConflict
		case errors.Is(err, sql.ErrNoRows),
			errors.Is(err, carvera.ErrJobNotFound),
			errors.Is(err, carvera.ErrProfileNotFound),
			errors.Is(err, carvera.ErrToolNotFound),
			errors.Is(err, carvera.ErrProposalNotFound),
			errors.Is(err, carvera.ErrSetupSheetNotFound),
			errors.Is(err, carvera.ErrSetupOperationNotFound),
			errors.Is(err, carvera.ErrFlightRecordingNotFound),
			errors.Is(err, carvera.ErrProbeCalibrationNotFound),
			errors.Is(err, carvera.ErrFAIReportNotFound),
			errors.Is(err, carvera.ErrFAIPlanNotFound),
			errors.Is(err, carvera.ErrSurfaceMapNotFound),
			errors.Is(err, carvera.ErrCheckpointNotFound),
			errors.Is(err, carvera.ErrCalibrationNotFound),
			errors.Is(err, carvera.ErrMediaNotFound):
			code = http.StatusNotFound
		case errors.Is(err, carvera.ErrDisconnected):
			code = http.StatusServiceUnavailable
		case errors.Is(err, context.DeadlineExceeded):
			code = http.StatusGatewayTimeout
		}
		msg := err.Error()
		if errors.Is(err, sql.ErrNoRows) && msg == sql.ErrNoRows.Error() {
			msg = "requested record not found"
		}
		v = map[string]any{"error": msg, "result": v}
	}
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
func accepted(w http.ResponseWriter, v carvera.Record, err error) {
	if err != nil {
		respond(w, nil, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Location", "/operations/"+v.ID)
	w.WriteHeader(http.StatusAccepted)
	_ = json.NewEncoder(w).Encode(v)
}
func isWireEventKind(kind string) bool {
	switch kind {
	case "transport_rx", "transport_tx", "wire_rx", "wire_tx":
		return true
	}
	return false
}

func (s Server) events(w http.ResponseWriter, r *http.Request) {
	after := uint64(0)
	if value := r.Header.Get("Last-Event-ID"); value != "" {
		v, e := strconv.ParseUint(value, 10, 64)
		if e != nil {
			respond(w, nil, e)
			return
		}
		after = v
	}
	includeWire := r.URL.Query().Get("include_wire") == "1" || strings.EqualFold(r.URL.Query().Get("include_wire"), "true")
	ch, cancel, gap := s.Machine.Events.Subscribe(after)
	defer cancel()
	if gap {
		http.Error(w, "event history gap; refresh status and reconnect without Last-Event-ID", http.StatusConflict)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Accel-Buffering", "no")
	rc := http.NewResponseController(w)
	write := func(s string) error {
		_ = rc.SetWriteDeadline(time.Now().Add(5 * time.Second))
		if _, e := io.WriteString(w, s); e != nil {
			return e
		}
		return rc.Flush()
	}
	if write(": connected\n\n") != nil {
		return
	}
	tick := time.NewTicker(10 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-tick.C:
			if write(": heartbeat\n\n") != nil {
				return
			}
		case e, ok := <-ch:
			if !ok {
				return
			}
			if !includeWire && isWireEventKind(e.Kind) {
				continue
			}
			b, _ := json.Marshal(e)
			if write(fmt.Sprintf("id: %d\nevent: %s\ndata: %s\n\n", e.ID, strings.ReplaceAll(e.Kind, "\n", ""), b)) != nil {
				return
			}
		}
	}
}
