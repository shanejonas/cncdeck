package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"cncdeck/carvera"
	"cncdeck/mcp"
)

func (s Server) agenticRoutes(mux *http.ServeMux) {
	// Tool Library
	mux.HandleFunc("GET /tool-library", func(w http.ResponseWriter, r *http.Request) {
		v, err := s.Machine.ListTools()
		respond(w, v, err)
	})
	mux.HandleFunc("GET /tool-library/export", func(w http.ResponseWriter, r *http.Request) {
		data, contentType, filename, err := s.Machine.ExportTools(r.URL.Query().Get("format"))
		if err != nil {
			respond(w, nil, err)
			return
		}
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("Content-Disposition", `attachment; filename="`+filename+`"`)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(data)
	})
	mux.HandleFunc("POST /tool-library/import", func(w http.ResponseWriter, r *http.Request) {
		const maxImportBytes = 4 << 20 // 4 MiB
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxImportBytes))
		if err != nil {
			respond(w, nil, err)
			return
		}
		q := r.URL.Query()
		ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
		if semi := strings.IndexByte(ct, ';'); semi >= 0 {
			ct = strings.TrimSpace(ct[:semi])
		}

		isRaw := r.Header.Get("X-CNCdeck-Raw-Import") == "1" ||
			q.Get("filename") != "" ||
			(ct != "" && ct != "application/json")

		var req carvera.ToolImportRequest
		if !isRaw {
			dec := json.NewDecoder(bytes.NewReader(raw))
			dec.DisallowUnknownFields()
			var decoded carvera.ToolImportRequest
			if err := dec.Decode(&decoded); err == nil {
				var trailing any
				if err := dec.Decode(&trailing); err == io.EOF {
					req = decoded
				} else if ct == "application/json" {
					respond(w, nil, errors.New("expected exactly one JSON object"))
					return
				} else {
					isRaw = true
				}
			} else if ct == "application/json" && !json.Valid(raw) {
				respond(w, nil, err)
				return
			} else {
				// Direct JSON tool library upload (e.g. .camtools, Fusion 360 JSON, CNCdeck export)
				// or raw non-JSON file without Content-Type header.
				isRaw = true
			}
		}

		if isRaw {
			req.Data = raw
		}

		if v := q.Get("filename"); v != "" && req.Filename == "" {
			req.Filename = v
		}
		if v := q.Get("mode"); v != "" && req.Mode == "" {
			req.Mode = v
		}
		if v := q.Get("numbering"); v != "" && req.Numbering == "" {
			req.Numbering = v
		}
		if v := q.Get("auto_assign_numbers"); v != "" {
			b, err := strconv.ParseBool(v)
			if err != nil {
				respond(w, nil, errors.New("auto_assign_numbers must be a boolean"))
				return
			}
			req.AutoAssignNumbers = b
		}
		if v := q.Get("start_number"); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil {
				respond(w, nil, errors.New("start_number must be an integer"))
				return
			}
			req.StartNumber = n
		}
		if v := q.Get("dry_run"); v != "" {
			b, err := strconv.ParseBool(v)
			if err != nil {
				respond(w, nil, errors.New("dry_run must be a boolean"))
				return
			}
			req.DryRun = b
		}

		res, err := s.Machine.ImportTools(req)
		respond(w, res, err)
	})
	mux.HandleFunc("GET /tool-library/{number}", func(w http.ResponseWriter, r *http.Request) {
		num, err := strconv.Atoi(r.PathValue("number"))
		if err != nil {
			respond(w, nil, errors.New("tool number must be an integer"))
			return
		}
		v, err := s.Machine.GetTool(num)
		respond(w, v, err)
	})
	mux.HandleFunc("PUT /tool-library/{number}", func(w http.ResponseWriter, r *http.Request) {
		num, err := strconv.Atoi(r.PathValue("number"))
		if err != nil {
			respond(w, nil, errors.New("tool number must be an integer"))
			return
		}
		var def carvera.ToolDefinition
		if err := decode(w, r, &def); err != nil {
			respond(w, nil, err)
			return
		}
		if def.Number == 0 {
			def.Number = num
		} else if def.Number != num {
			respond(w, nil, errors.New("tool number in body does not match URL path"))
			return
		}
		v, err := s.Machine.UpsertTool(def)
		respond(w, v, err)
	})
	mux.HandleFunc("DELETE /tool-library/{number}", func(w http.ResponseWriter, r *http.Request) {
		num, err := strconv.Atoi(r.PathValue("number"))
		if err != nil {
			respond(w, nil, errors.New("tool number must be an integer"))
			return
		}
		err = s.Machine.DeleteTool(num)
		respond(w, map[string]bool{"deleted": err == nil}, err)
	})

	// Autonomy Policy & Agent Activity
	mux.HandleFunc("GET /agent/activity", func(w http.ResponseWriter, r *http.Request) {
		limit := 50
		if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
			if n, err := strconv.Atoi(raw); err == nil && n > 0 && n <= 200 {
				limit = n
			}
		}
		respond(w, s.Machine.AgentActivity(limit), nil)
	})
	mux.HandleFunc("GET /autonomy", func(w http.ResponseWriter, r *http.Request) {
		v, err := s.Machine.Autonomy()
		respond(w, v, err)
	})
	mux.HandleFunc("PUT /autonomy", func(w http.ResponseWriter, r *http.Request) {
		var policy carvera.AutonomyPolicy
		if err := decode(w, r, &policy); err != nil {
			respond(w, nil, err)
			return
		}
		v, err := s.Machine.SetAutonomy(policy)
		respond(w, v, err)
	})
	mux.HandleFunc("POST /autonomy/evaluate", func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			Action carvera.ActionClass `json:"action"`
			Actor  string              `json:"actor"`
		}
		if err := decode(w, r, &q); err != nil {
			respond(w, nil, err)
			return
		}
		v, err := s.Machine.EvaluateAutonomy(q.Action, q.Actor)
		respond(w, v, err)
	})

	// Pending Approvals
	mux.HandleFunc("GET /approvals", func(w http.ResponseWriter, r *http.Request) {
		v, err := s.Machine.ListProposals(r.URL.Query().Get("state"))
		respond(w, v, err)
	})
	mux.HandleFunc("POST /approvals", func(w http.ResponseWriter, r *http.Request) {
		var q carvera.ProposalRequest
		if err := decode(w, r, &q); err != nil {
			respond(w, nil, err)
			return
		}
		v, err := s.Machine.CreateProposal(q)
		if err != nil {
			respond(w, nil, err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(v)
	})
	mux.HandleFunc("GET /approvals/{id}", func(w http.ResponseWriter, r *http.Request) {
		v, err := s.Machine.GetProposal(r.PathValue("id"))
		respond(w, v, err)
	})
	mux.HandleFunc("POST /approvals/{id}/approve", func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			DecidedBy string `json:"decided_by"`
			Note      string `json:"note"`
		}
		if err := decodeOptional(w, r, &q); err != nil {
			respond(w, nil, err)
			return
		}
		v, err := s.Machine.ApproveProposal(r.Context(), r.PathValue("id"), q.DecidedBy, q.Note, nil)
		respond(w, v, err)
	})
	mux.HandleFunc("POST /approvals/{id}/reject", func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			DecidedBy string `json:"decided_by"`
			Note      string `json:"note"`
		}
		if err := decodeOptional(w, r, &q); err != nil {
			respond(w, nil, err)
			return
		}
		v, err := s.Machine.RejectProposal(r.PathValue("id"), q.DecidedBy, q.Note)
		respond(w, v, err)
	})

	// General Probing Routines
	mux.HandleFunc("POST /machining/probe-routines/review", func(w http.ResponseWriter, r *http.Request) {
		var q carvera.GeneralProbeSpec
		if err := decode(w, r, &q); err != nil {
			respond(w, nil, err)
			return
		}
		v, err := s.Machine.ReviewGeneralProbe(r.Context(), q)
		respond(w, v, err)
	})
	mux.HandleFunc("POST /machining/probe-routines/run", func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			ReviewID  string `json:"review_id"`
			Confirmed bool   `json:"confirmed"`
		}
		if err := decode(w, r, &q); err != nil {
			respond(w, nil, err)
			return
		}
		v, err := s.Machine.RunGeneralProbe(r.Context(), q.ReviewID, q.Confirmed)
		accepted(w, v, err)
	})

	// Live Overrides & Safe MDI
	mux.HandleFunc("POST /machining/overrides/feed", func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			Percent int `json:"percent"`
		}
		if err := decode(w, r, &q); err != nil {
			respond(w, nil, err)
			return
		}
		v, err := s.Machine.SetFeedOverride(r.Context(), q.Percent)
		respond(w, v, err)
	})
	mux.HandleFunc("POST /machining/overrides/spindle", func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			Percent int `json:"percent"`
		}
		if err := decode(w, r, &q); err != nil {
			respond(w, nil, err)
			return
		}
		v, err := s.Machine.SetSpindleOverride(r.Context(), q.Percent)
		respond(w, v, err)
	})
	mux.HandleFunc("POST /machining/mdi", func(w http.ResponseWriter, r *http.Request) {
		var q carvera.MDIRequest
		if err := decode(w, r, &q); err != nil {
			respond(w, nil, err)
			return
		}
		v, err := s.Machine.RunMDI(r.Context(), q)
		respond(w, v, err)
	})

	// Multi-Op Setup Sheets
	mux.HandleFunc("GET /setup-sheets", func(w http.ResponseWriter, r *http.Request) {
		v, err := s.Machine.ListSetupSheets()
		respond(w, v, err)
	})
	mux.HandleFunc("POST /setup-sheets", func(w http.ResponseWriter, r *http.Request) {
		var q carvera.SetupSheet
		if err := decodeMax(w, r, &q, 1<<20); err != nil {
			respond(w, nil, err)
			return
		}
		v, err := s.Machine.SaveSetupSheet(q)
		respond(w, v, err)
	})
	mux.HandleFunc("GET /setup-sheets/{id}", func(w http.ResponseWriter, r *http.Request) {
		v, err := s.Machine.GetSetupSheet(r.PathValue("id"))
		respond(w, v, err)
	})
	mux.HandleFunc("PUT /setup-sheets/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		var q carvera.SetupSheet
		if err := decodeMax(w, r, &q, 1<<20); err != nil {
			respond(w, nil, err)
			return
		}
		if q.ID != "" && q.ID != id {
			respond(w, nil, errors.New("setup sheet id in body does not match URL path"))
			return
		}
		q.ID = id
		v, err := s.Machine.SaveSetupSheet(q)
		respond(w, v, err)
	})
	mux.HandleFunc("DELETE /setup-sheets/{id}", func(w http.ResponseWriter, r *http.Request) {
		err := s.Machine.DeleteSetupSheet(r.PathValue("id"))
		respond(w, map[string]bool{"deleted": err == nil}, err)
	})
	mux.HandleFunc("POST /setup-sheets/{id}/operations/{opId}", func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			Status string `json:"status"`
			JobID  string `json:"job_id"`
			Notes  string `json:"notes"`
		}
		if err := decode(w, r, &q); err != nil {
			respond(w, nil, err)
			return
		}
		v, err := s.Machine.UpdateSetupOperation(r.PathValue("id"), r.PathValue("opId"), q.Status, q.JobID, q.Notes)
		respond(w, v, err)
	})

	// Camera Snapshot Proxy & Live MJPEG Stream
	mux.HandleFunc("GET /camera/status", func(w http.ResponseWriter, r *http.Request) {
		raw := strings.TrimSpace(s.CameraSnapshotURL)
		out := map[string]any{
			"configured":          raw != "",
			"streaming_supported": raw != "",
		}
		if raw != "" {
			if strings.HasPrefix(raw, "sim://") {
				out["backend"] = "sim"
			} else if backend, _, err := carvera.ParseCameraSource(raw); err == nil {
				out["backend"] = backend
			}
			out["stream_url"] = "/camera/stream"
		}
		if s.Machine != nil {
			st := s.Machine.CameraStreamStatus()
			out["stream_capturing"] = st.Capturing
			out["stream_subscribers"] = st.Subscribers
			out["stream_fps"] = st.FPS
			out["stream_frame_count"] = st.FrameCount
			if st.LastError != "" {
				out["stream_error"] = st.LastError
			}
		}
		respond(w, out, nil)
	})
	mux.HandleFunc("GET /camera/snapshot", func(w http.ResponseWriter, r *http.Request) {
		rawURL := strings.TrimSpace(s.CameraSnapshotURL)
		if rawURL == "" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "camera snapshot URL is not configured", "result": nil})
			return
		}
		data, mediaType, err := s.Machine.LiveCameraSnapshot(r.Context(), rawURL)
		if err != nil {
			code := http.StatusBadGateway
			if errors.Is(err, context.DeadlineExceeded) {
				code = http.StatusGatewayTimeout
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(code)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": err.Error(), "result": nil})
			return
		}
		w.Header().Set("Content-Type", mediaType)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(data)
	})
	mux.HandleFunc("GET /camera/stream", func(w http.ResponseWriter, r *http.Request) {
		rawURL := strings.TrimSpace(s.CameraSnapshotURL)
		if rawURL == "" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "camera snapshot URL is not configured", "result": nil})
			return
		}
		fps := 15
		if rawFPS := strings.TrimSpace(r.URL.Query().Get("fps")); rawFPS != "" {
			parsed, err := strconv.Atoi(rawFPS)
			if err != nil || parsed < 1 || parsed > 30 {
				respond(w, nil, errors.New("fps must be an integer between 1 and 30"))
				return
			}
			fps = parsed
		}
		sub, err := s.Machine.SubscribeCameraStream(r.Context(), rawURL, fps)
		if err != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": err.Error(), "result": nil})
			return
		}
		defer sub.Close()

		const boundary = "cncdeckframe"
		w.Header().Set("Content-Type", "multipart/x-mixed-replace; boundary="+boundary)
		w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
		w.Header().Set("X-Accel-Buffering", "no")
		w.WriteHeader(http.StatusOK)
		rc := http.NewResponseController(w)
		_ = rc.Flush()

		for {
			select {
			case <-r.Context().Done():
				return
			case frame, ok := <-sub.Frames():
				if !ok {
					return
				}
				if len(frame.Data) == 0 {
					continue
				}
				_ = rc.SetWriteDeadline(time.Now().Add(10 * time.Second))
				header := fmt.Sprintf("--%s\r\nContent-Type: %s\r\nContent-Length: %d\r\n\r\n", boundary, frame.ContentType, len(frame.Data))
				if _, wErr := io.WriteString(w, header); wErr != nil {
					return
				}
				if _, wErr := w.Write(frame.Data); wErr != nil {
					return
				}
				if _, wErr := io.WriteString(w, "\r\n"); wErr != nil {
					return
				}
				if fErr := rc.Flush(); fErr != nil {
					return
				}
			}
		}
	})

	// Streamable HTTP MCP Endpoint
	mcpServer := mcp.NewServer(s.Machine, s.CameraSnapshotURL)
	mux.HandleFunc("POST /mcp", mcpServer.HandleHTTP)
}

func decodeOptional(w http.ResponseWriter, r *http.Request, v any) error {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64*1024))
	if err != nil {
		return err
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return errors.New("expected exactly one JSON object")
	}
	return nil
}
