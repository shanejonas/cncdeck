package api

import (
	"cncdeck/carvera"
	"cncdeck/workspace"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
)

func (s Server) workspaceRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /workspace/jaws/indication/position", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		revision, err := strconv.Atoi(q.Get("revision"))
		if err != nil {
			respond(w, nil, errors.New("a saved setup revision is required"))
			return
		}
		position, err := s.Machine.InspectJawPosition(revision, q.Get("vise_id"))
		respond(w, position, err)
	})
	mux.HandleFunc("POST /workspace/jaws/indication/jog-connection", func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			Action string `json:"action"`
		}
		if e := decode(w, r, &q); e != nil {
			respond(w, nil, e)
			return
		}
		v, e := s.Machine.JawJogConnection(r.Context(), q.Action)
		respond(w, v, e)
	})
	mux.HandleFunc("POST /workspace/jaws/indication/review", func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			Revision int     `json:"revision"`
			Vise     string  `json:"vise_id"`
			Mode     string  `json:"mode"`
			Gap      float64 `json:"estimated_gap_mm"`
		}
		if e := decode(w, r, &q); e != nil {
			respond(w, nil, e)
			return
		}
		v, e := s.Machine.ReviewJaw(r.Context(), q.Revision, q.Vise, q.Mode, q.Gap)
		respond(w, v, e)
	})
	mux.HandleFunc("POST /workspace/jaws/indication/run", func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			ID        string `json:"review_id"`
			Confirmed bool   `json:"confirmed_staging_and_clearance"`
		}
		if e := decode(w, r, &q); e != nil {
			respond(w, nil, e)
			return
		}
		v, e := s.Machine.RunJawSweep(r.Context(), q.ID, q.Confirmed)
		respond(w, v, e)
	})
	mux.HandleFunc("GET /workspace/jaws/indication/latest", func(w http.ResponseWriter, r *http.Request) {
		v, e := s.Machine.LatestJawReading(r.URL.Query().Get("vise_id"))
		respond(w, v, e)
	})
	mux.HandleFunc("POST /workspace/jaws/preview", func(w http.ResponseWriter, r *http.Request) {
		var q workspace.JawRequest
		if e := decode(w, r, &q); e != nil {
			respond(w, nil, e)
			return
		}
		if q.Action == "simulate-clamp" && s.Machine.Status().Capability == carvera.Machining {
			respond(w, nil, carvera.ErrForbidden)
			return
		}
		if q.Action == "report-clamped" || q.Action == "report-released" {
			respond(w, nil, errors.New("use /workspace/jaws/clamp-report to persist an operator report"))
			return
		}
		v, e := workspace.PreviewJaws(q)
		respond(w, v, e)
	})
	mux.HandleFunc("POST /workspace/jaws/indication/plan", func(w http.ResponseWriter, r *http.Request) {
		if s.Machine.Status().Capability == carvera.Machining {
			respond(w, nil, carvera.ErrForbidden)
			return
		}
		var q workspace.FaceRequest
		if e := decode(w, r, &q); e != nil {
			respond(w, nil, e)
			return
		}
		v, e := workspace.PlanFace(q)
		respond(w, v, e)
	})
	mux.HandleFunc("POST /workspace/jaws/indication/simulate", func(w http.ResponseWriter, r *http.Request) {
		if s.Machine.Status().Capability == carvera.Machining {
			respond(w, nil, carvera.ErrForbidden)
			return
		}
		var q workspace.FaceRequest
		if e := decode(w, r, &q); e != nil {
			respond(w, nil, e)
			return
		}
		v, e := workspace.SimulateFace(q)
		respond(w, v, e)
	})
	mux.HandleFunc("POST /workspace/jaws/search", func(w http.ResponseWriter, r *http.Request) {
		var q workspace.JawSearch
		if e := decode(w, r, &q); e != nil {
			respond(w, nil, e)
			return
		}
		v, e := workspace.SearchJaws(q)
		respond(w, v, e)
	})
	mux.HandleFunc("POST /workspace/jaws/commit", func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			Revision  int                    `json:"revision"`
			Candidate workspace.JawCandidate `json:"candidate"`
		}
		if e := decode(w, r, &q); e != nil {
			respond(w, nil, e)
			return
		}
		v, e := s.Machine.CommitWorkspaceCandidate(q.Revision, q.Candidate)
		respond(w, v, e)
	})
	mux.HandleFunc("POST /workspace/jaws/clamp-report", func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			Revision  int    `json:"revision"`
			ViseID    string `json:"vise_id"`
			Action    string `json:"action"`
			Confirmed bool   `json:"operator_reported"`
		}
		if e := decode(w, r, &q); e != nil {
			respond(w, nil, e)
			return
		}
		v, e := s.Machine.ReportWorkspaceClamp(q.Revision, q.ViseID, q.Action, q.Confirmed)
		respond(w, v, e)
	})

	mux.HandleFunc("GET /workspace/fixtures", func(w http.ResponseWriter, r *http.Request) { respond(w, workspace.Fixtures(), nil) })
	mux.HandleFunc("POST /workspace/fixtures/preview", func(w http.ResponseWriter, r *http.Request) {
		var q workspace.FixtureRequest
		if e := decode(w, r, &q); e != nil {
			respond(w, nil, e)
			return
		}
		v, e := workspace.PreviewFixture(q)
		respond(w, v, e)
	})
	mux.HandleFunc("POST /workspace/preflight", func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			Revision int    `json:"revision"`
			Program  string `json:"program"`
			workspace.ClearanceOptions
		}
		if e := decodeMax(w, r, &q, 48<<20); e != nil {
			respond(w, nil, e)
			return
		}
		s, e := s.Machine.Workspace()
		if e != nil {
			respond(w, nil, e)
			return
		}
		if s.Revision != q.Revision {
			respond(w, nil, errors.New("setup revision changed; reload before inspection"))
			return
		}
		v, e := workspace.InspectProgramWithClearance(s, []byte(q.Program), q.ClearanceOptions)
		respond(w, v, e)
	})
	mux.HandleFunc("POST /workspace/plans", func(w http.ResponseWriter, r *http.Request) {
		if s.Machine.Status().Capability == carvera.Machining {
			respond(w, nil, carvera.ErrForbidden)
			return
		}
		var q workspace.PlanRequest
		if e := decode(w, r, &q); e != nil {
			respond(w, nil, e)
			return
		}
		v, e := s.Machine.PlanWorkspace(q)
		respond(w, v, e)
	})
	mux.HandleFunc("POST /workspace/measurements/simulate", func(w http.ResponseWriter, r *http.Request) {
		if s.Machine.Status().Capability == carvera.Machining {
			respond(w, nil, carvera.ErrForbidden)
			return
		}
		var q workspace.SimulationRequest
		if e := decode(w, r, &q); e != nil {
			respond(w, nil, e)
			return
		}
		v, e := s.Machine.SimulateWorkspace(q)
		respond(w, v, e)
	})
	mux.HandleFunc("GET /workspace/measurements", func(w http.ResponseWriter, r *http.Request) {
		v, e := s.Machine.WorkspaceMeasurements()
		respond(w, v, e)
	})
	cache := s.Machine.WorkspaceModels()
	mux.HandleFunc("GET /workspace/models/{id}/mesh", func(w http.ResponseWriter, r *http.Request) { v, e := cache.Mesh(r.PathValue("id")); respond(w, v, e) })
	mux.HandleFunc("PUT /workspace/models/{id}/mesh", func(w http.ResponseWriter, r *http.Request) {
		var q workspace.MeshData
		d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<20))
		d.DisallowUnknownFields()
		if e := d.Decode(&q); e != nil {
			respond(w, nil, e)
			return
		}
		if e := d.Decode(new(any)); e != io.EOF {
			respond(w, nil, errors.New("expected one mesh object"))
			return
		}
		v, e := cache.SaveMesh(r.PathValue("id"), q)
		respond(w, v, e)
	})
	mux.HandleFunc("GET /workspace/models", func(w http.ResponseWriter, r *http.Request) { v, e := cache.List(); respond(w, v, e) })
	mux.HandleFunc("POST /workspace/models/download", func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			CatalogID string `json:"catalog_id"`
		}
		if e := decode(w, r, &q); e != nil {
			respond(w, nil, e)
			return
		}
		v, e := cache.Download(r.Context(), q.CatalogID)
		respond(w, v, e)
	})
	mux.HandleFunc("POST /workspace/models/import", func(w http.ResponseWriter, r *http.Request) {
		b, e := readFile(w, r)
		if e != nil {
			respond(w, nil, e)
			return
		}
		v, e := cache.Import(r.URL.Query().Get("name"), b, "", "")
		respond(w, v, e)
	})
	mux.HandleFunc("GET /workspace/models/{id}/original", func(w http.ResponseWriter, r *http.Request) {
		b, e := cache.Content(r.PathValue("id"))
		if e != nil {
			respond(w, nil, e)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write(b)
	})
	mux.HandleFunc("GET /workspace", func(w http.ResponseWriter, r *http.Request) { v, e := s.Machine.Workspace(); respond(w, v, e) })
	mux.HandleFunc("PUT /workspace", func(w http.ResponseWriter, r *http.Request) {
		var q workspace.Setup
		if e := decode(w, r, &q); e != nil {
			respond(w, nil, e)
			return
		}
		v, e := s.Machine.SaveWorkspace(q)
		respond(w, v, e)
	})
	mux.HandleFunc("POST /workspace/stock/update", func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			SizeMM               []float64 `json:"size_mm"`
			SupportHeightMM      *float64  `json:"support_height_mm"`
			MeasuredStepHeightMM *float64  `json:"measured_step_height_mm"`
			Reseat               bool      `json:"reseat"`
		}
		if e := decode(w, r, &q); e != nil {
			respond(w, nil, e)
			return
		}
		if len(q.SizeMM) != 3 {
			respond(w, nil, errors.New("size_mm must be an array of 3 numbers [x, y, z]"))
			return
		}
		size := workspace.Vec3{q.SizeMM[0], q.SizeMM[1], q.SizeMM[2]}
		v, e := s.Machine.UpdateWorkspaceStock(size, q.SupportHeightMM, q.MeasuredStepHeightMM, q.Reseat)
		respond(w, v, e)
	})
	mux.HandleFunc("GET /workspace/catalog", func(w http.ResponseWriter, r *http.Request) { respond(w, workspace.Catalog(), nil) })
	mux.HandleFunc("GET /workspace/history", func(w http.ResponseWriter, r *http.Request) { v, e := s.Machine.WorkspaceHistory(); respond(w, v, e) })
}
