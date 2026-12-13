package carvera

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// DebugBundleEntry describes one file packaged inside a job's debug bundle zip.
type DebugBundleEntry struct {
	Path        string `json:"path"`
	Bytes       int64  `json:"bytes"`
	ContentType string `json:"content_type,omitempty"`
}

// DebugBundleManifest is written as manifest.json inside every job debug bundle
// and returned by MCP/API export calls.
type DebugBundleManifest struct {
	Version     string             `json:"version"`
	GeneratedAt time.Time          `json:"generated_at"`
	JobID       string             `json:"job_id"`
	JobName     string             `json:"job_name,omitempty"`
	HasVideo    bool               `json:"has_video"`
	HasAudio    bool               `json:"has_audio"`
	Checkpoints int                `json:"checkpoints"`
	Files       []DebugBundleEntry `json:"files"`
}

// WriteJobDebugBundle streams a complete per-job debug bundle (.zip) containing:
//   - program.nc (exact canonical G-code from SQLite)
//   - flight_recording.json (telemetry samples, 2 Hz acoustic FFT, alerts, media timeline)
//   - postrun_analysis.json (CutSim vs. measured scorecards, hotspots, calibration proposals)
//   - workspace.json & tool_library.json
//   - checkpoints/<id>.<ext> (any visual checkpoints captured for this job)
//   - video.mp4 (webcam recording, stored uncompressed with zip.Store)
//   - audio.wav (16 kHz mono mic recording, compressed with zip.Deflate)
//   - manifest.json
func (c *Controller) WriteJobDebugBundle(ctx context.Context, jobID string, dst io.Writer) (DebugBundleManifest, error) {
	jobID = strings.TrimSpace(jobID)
	if jobID == "" {
		return DebugBundleManifest{}, errors.New("job_id is required")
	}

	rec, recErr := c.GetFlightRecording(jobID)
	jobRec, progBytes, jobErr := c.JobProgram(ctx, jobID)
	if recErr != nil && jobErr != nil {
		return DebugBundleManifest{}, recErr
	}

	jobName := rec.JobName
	if jobName == "" {
		jobName = jobRec.Name
	}

	manifest := DebugBundleManifest{
		Version:     "1",
		GeneratedAt: time.Now().UTC(),
		JobID:       jobID,
		JobName:     jobName,
		Files:       []DebugBundleEntry{},
	}

	zw := zip.NewWriter(dst)
	addBytes := func(name, contentType string, method uint16, data []byte) error {
		hdr := &zip.FileHeader{
			Name:     name,
			Method:   method,
			Modified: time.Now().UTC(),
		}
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			return err
		}
		if _, err := w.Write(data); err != nil {
			return err
		}
		manifest.Files = append(manifest.Files, DebugBundleEntry{
			Path:        name,
			Bytes:       int64(len(data)),
			ContentType: contentType,
		})
		return nil
	}
	addFile := func(name, contentType string, method uint16, srcPath string) error {
		f, err := os.Open(srcPath)
		if err != nil {
			return err
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil {
			return err
		}
		hdr := &zip.FileHeader{
			Name:     name,
			Method:   method,
			Modified: info.ModTime().UTC(),
		}
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			return err
		}
		n, err := io.Copy(w, f)
		if err != nil {
			return err
		}
		manifest.Files = append(manifest.Files, DebugBundleEntry{
			Path:        name,
			Bytes:       n,
			ContentType: contentType,
		})
		return nil
	}

	// 1. Canonical G-code program.
	if len(progBytes) == 0 && rec.ProgramSHA256 != "" {
		progBytes, _ = c.ProgramBlobBySHA256(rec.ProgramSHA256)
	}
	if len(progBytes) > 0 {
		if err := addBytes("program.nc", "text/plain", zip.Deflate, progBytes); err != nil {
			_ = zw.Close()
			return DebugBundleManifest{}, err
		}
	}

	// 2. Flight recording JSON & Post-Run Analysis JSON.
	if recErr == nil {
		if raw, err := json.MarshalIndent(rec, "", "  "); err == nil {
			if err := addBytes("flight_recording.json", "application/json", zip.Deflate, raw); err != nil {
				_ = zw.Close()
				return DebugBundleManifest{}, err
			}
		}
		if analysis, err := c.AnalyzeFlightRecording(ctx, jobID); err == nil {
			if raw, err := json.MarshalIndent(analysis, "", "  "); err == nil {
				if err := addBytes("postrun_analysis.json", "application/json", zip.Deflate, raw); err != nil {
					_ = zw.Close()
					return DebugBundleManifest{}, err
				}
			}
		}
	}

	// 3. Workspace setup & tool library snapshot.
	if ws, err := c.Workspace(); err == nil {
		if raw, err := json.MarshalIndent(ws, "", "  "); err == nil {
			if err := addBytes("workspace.json", "application/json", zip.Deflate, raw); err != nil {
				_ = zw.Close()
				return DebugBundleManifest{}, err
			}
		}
	}
	tools := rec.ToolsSnapshot
	if len(tools) == 0 {
		tools, _ = c.ListTools()
	}
	if len(tools) > 0 {
		if raw, err := json.MarshalIndent(tools, "", "  "); err == nil {
			if err := addBytes("tool_library.json", "application/json", zip.Deflate, raw); err != nil {
				_ = zw.Close()
				return DebugBundleManifest{}, err
			}
		}
	}

	// 4. Visual checkpoints belonging to this job.
	if cps, err := c.ListVisualCheckpoints(jobID); err == nil {
		for _, cp := range cps {
			img, ct, imgErr := c.ReadVisualCheckpointImage(cp.ID)
			if imgErr != nil || len(img) == 0 {
				continue
			}
			ext, ok := visionExtensionForContentType(ct)
			if !ok {
				ext = ".jpg"
			}
			entryName := fmt.Sprintf("checkpoints/%s_%s%s", cp.Stage, cp.ID, ext)
			if err := addBytes(entryName, ct, zip.Store, img); err != nil {
				_ = zw.Close()
				return DebugBundleManifest{}, err
			}
			manifest.Checkpoints++
		}
	}

	// 5. Recorded webcam video(s) (zip.Store — already H.264 compressed) and mic audio WAV(s) (zip.Deflate).
	for _, mf := range c.FlightMediaFiles(jobID) {
		method := zip.Deflate
		if mf.IsVideo {
			method = zip.Store
		}
		if err := addFile(mf.RelPath, mf.ContentType, method, mf.AbsPath); err != nil {
			_ = zw.Close()
			return DebugBundleManifest{}, err
		}
		if mf.IsVideo {
			manifest.HasVideo = true
		} else {
			manifest.HasAudio = true
		}
	}

	// 6. Write manifest.json last so it inventories every included file accurately.
	manifestRaw, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		_ = zw.Close()
		return DebugBundleManifest{}, err
	}
	if err := addBytes("manifest.json", "application/json", zip.Deflate, manifestRaw); err != nil {
		_ = zw.Close()
		return DebugBundleManifest{}, err
	}

	if err := zw.Close(); err != nil {
		return DebugBundleManifest{}, err
	}
	return manifest, nil
}

// ExportJobDebugBundle writes a job's debug bundle zip to outputPath (or a
// default path inside the job's media directory when outputPath is empty).
func (c *Controller) ExportJobDebugBundle(ctx context.Context, jobID, outputPath string) (DebugBundleManifest, string, error) {
	jobID = strings.TrimSpace(jobID)
	if !validMediaJobID(jobID) {
		return DebugBundleManifest{}, "", errors.New("invalid job_id")
	}
	target := strings.TrimSpace(outputPath)
	if target == "" {
		base := c.mediaBaseDir()
		if base == "" {
			base = os.TempDir()
		}
		target = filepath.Join(base, jobID, fmt.Sprintf("cncdeck-debug-%s.zip", jobID))
	}
	if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
		return DebugBundleManifest{}, "", err
	}
	tmp, err := os.CreateTemp(filepath.Dir(target), ".bundle-*.zip")
	if err != nil {
		return DebugBundleManifest{}, "", err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	manifest, err := c.WriteJobDebugBundle(ctx, jobID, tmp)
	if err != nil {
		_ = tmp.Close()
		return DebugBundleManifest{}, "", err
	}
	if err := tmp.Close(); err != nil {
		return DebugBundleManifest{}, "", err
	}
	if err := os.Rename(tmpPath, target); err != nil {
		return DebugBundleManifest{}, "", err
	}
	cleanup = false
	return manifest, target, nil
}
