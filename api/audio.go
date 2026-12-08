package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"cncdeck/carvera"
)

func (s Server) audioRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /machining/audio/status", func(w http.ResponseWriter, r *http.Request) {
		respond(w, s.Machine.AudioStatus(r.Context()), nil)
	})

	mux.HandleFunc("GET /machining/audio/devices", func(w http.ResponseWriter, r *http.Request) {
		respond(w, s.Machine.ListAudioDevices(r.Context()), nil)
	})

	mux.HandleFunc("POST /machining/audio/start", func(w http.ResponseWriter, r *http.Request) {
		var cfg carvera.AudioConfig
		if r.Body != nil {
			if err := decode(w, r, &cfg); err != nil && !errors.Is(err, io.EOF) {
				respond(w, nil, err)
				return
			}
		}
		v, err := s.Machine.StartAudio(r.Context(), cfg, false)
		respond(w, v, err)
	})

	mux.HandleFunc("POST /machining/audio/stop", func(w http.ResponseWriter, r *http.Request) {
		respond(w, s.Machine.StopAudio(), nil)
	})

	mux.HandleFunc("PUT /machining/audio/config", func(w http.ResponseWriter, r *http.Request) {
		var cfg carvera.AudioConfig
		if err := decode(w, r, &cfg); err != nil {
			respond(w, nil, err)
			return
		}
		v, err := s.Machine.UpdateAudioConfig(cfg)
		respond(w, v, err)
	})

	mux.HandleFunc("GET /machining/audio/stream", s.audioStream)
}

func (s Server) audioStream(w http.ResponseWriter, r *http.Request) {
	ch, unsub := s.Machine.SubscribeAudio()
	defer unsub()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")

	rc := http.NewResponseController(w)
	write := func(msg string) error {
		_ = rc.SetWriteDeadline(time.Now().Add(5 * time.Second))
		if _, err := io.WriteString(w, msg); err != nil {
			return err
		}
		return rc.Flush()
	}

	statusBytes, err := json.Marshal(s.Machine.AudioStatus(r.Context()))
	if err != nil {
		return
	}
	if write(fmt.Sprintf("event: audio_status\ndata: %s\n\n", statusBytes)) != nil {
		return
	}

	tick := time.NewTicker(15 * time.Second)
	defer tick.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-tick.C:
			if write(": ping\n\n") != nil {
				return
			}
		case frame, ok := <-ch:
			if !ok {
				return
			}
			b, err := json.Marshal(frame)
			if err != nil {
				continue
			}
			if write(fmt.Sprintf("event: audio_fft\ndata: %s\n\n", b)) != nil {
				return
			}
		}
	}
}
