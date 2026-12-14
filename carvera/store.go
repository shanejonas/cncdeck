package carvera

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"

	_ "modernc.org/sqlite"
)

type Observation struct {
	At     time.Time `json:"at"`
	State  string    `json:"state"`
	Detail string    `json:"detail,omitempty"`
}
type ToolSegmentSummary struct {
	Tool             int     `json:"tool"`
	StartLine        int     `json:"start_line"`
	EndLine          int     `json:"end_line"`
	EstimatedSeconds float64 `json:"estimated_seconds,omitempty"`
}

type JobVerifyProgress struct {
	Stage      string  `json:"stage"` // "verifying_sd", "checking_setup", "starting_firmware"
	Bytes      int     `json:"bytes,omitempty"`
	TotalBytes int     `json:"total_bytes,omitempty"`
	Percent    float64 `json:"percent"`
}

type Record struct {
	ID               string               `json:"id"`
	Kind             string               `json:"kind"`
	Target           string               `json:"target"`
	State            string               `json:"state"`
	RequestedAction  string               `json:"requested_action,omitempty"`
	JobID            string               `json:"job_id,omitempty"`
	File             string               `json:"file,omitempty"`
	Name             string               `json:"name,omitempty"`
	RequiredTools    []int                `json:"required_tools,omitempty"`
	TotalLines       int                  `json:"total_lines,omitempty"`
	EstimatedSeconds float64              `json:"estimated_seconds,omitempty"`
	ToolSchedule     []ToolSegmentSummary `json:"tool_schedule,omitempty"`
	VerifyProgress     *JobVerifyProgress   `json:"verify_progress,omitempty"`
	RestartSourceJobID string               `json:"restart_source_job_id,omitempty"`
	RestartTargetLine  int                  `json:"restart_target_line,omitempty"`
	SHA256             string               `json:"sha256,omitempty"`
	Error            string               `json:"error,omitempty"`
	Result           json.RawMessage      `json:"result,omitempty"`
	Observations     []Observation        `json:"observations"`
	CreatedAt        time.Time            `json:"created_at"`
	UpdatedAt        time.Time            `json:"updated_at"`
}
type File struct {
	Path     string `json:"path"`
	SHA256   string `json:"sha256"`
	Bytes    int    `json:"bytes"`
	Verified bool   `json:"verified"`
}
type store struct {
	db     *sql.DB
	target string
	lock   *os.File
}

func newID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}
func openStore(name, target string) (*store, error) {
	var dbLock *os.File
	if name == "" {
		name = ":memory:"
	}
	if name != ":memory:" {
		if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
			return nil, err
		}
		var err error
		dbLock, err = lockFile(name + ".lock")
		if err != nil {
			return nil, err
		}
	}
	db, err := sql.Open("sqlite", name)
	if err != nil {
		if dbLock != nil {
			dbLock.Close()
		}
		return nil, err
	}
	db.SetMaxOpenConns(1)
	_, err = db.Exec(`PRAGMA journal_mode=WAL; PRAGMA synchronous=FULL; PRAGMA busy_timeout=5000;
	CREATE TABLE IF NOT EXISTS settings (target TEXT NOT NULL, key TEXT NOT NULL, data TEXT NOT NULL, PRIMARY KEY(target,key));
 CREATE TABLE IF NOT EXISTS records (id TEXT PRIMARY KEY, target TEXT NOT NULL, kind TEXT NOT NULL, data TEXT NOT NULL);
	CREATE TABLE IF NOT EXISTS requests (target TEXT NOT NULL, scope TEXT NOT NULL, key TEXT NOT NULL, fingerprint TEXT NOT NULL, id TEXT NOT NULL, PRIMARY KEY(target,scope,key));
	CREATE TABLE IF NOT EXISTS files (target TEXT NOT NULL, path TEXT NOT NULL, data TEXT NOT NULL, PRIMARY KEY(target,path));
	CREATE TABLE IF NOT EXISTS program_blobs (sha256 TEXT PRIMARY KEY, data BLOB NOT NULL, bytes INTEGER NOT NULL, created_at TEXT NOT NULL);`)
	if err != nil {
		db.Close()
		if dbLock != nil {
			dbLock.Close()
		}
		return nil, err
	}
	return &store{db: db, target: target, lock: dbLock}, nil
}
func (s *store) close() {
	s.db.Close()
	if s.lock != nil {
		s.lock.Close()
	}
}
func (s *store) save(r *Record) error {
	r.UpdatedAt = time.Now().UTC()
	if r.CreatedAt.IsZero() {
		r.CreatedAt = r.UpdatedAt
	}
	r.Target = s.target
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT INTO records(id,target,kind,data) VALUES(?,?,?,?) ON CONFLICT(id) DO UPDATE SET data=excluded.data`, r.ID, s.target, r.Kind, string(b))
	return err
}
func (s *store) get(id string) (Record, error) {
	var b string
	err := s.db.QueryRow(`SELECT data FROM records WHERE id=? AND target=?`, id, s.target).Scan(&b)
	if err != nil {
		return Record{}, err
	}
	var r Record
	err = json.Unmarshal([]byte(b), &r)
	return r, err
}
func (s *store) delete(id string) error {
	_, err := s.db.Exec(`DELETE FROM records WHERE id=? AND target=?`, id, s.target)
	return err
}
func (s *store) list(kind string) ([]Record, error) {
	rows, err := s.db.Query(`SELECT data FROM records WHERE target=? AND (?='' OR kind=?) ORDER BY id`, s.target, kind, kind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Record{}
	for rows.Next() {
		var b string
		var r Record
		if err = rows.Scan(&b); err != nil {
			return nil, err
		}
		if err = json.Unmarshal([]byte(b), &r); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}
func terminal(state string) bool {
	switch state {
	case "completed", "failed", "canceled", "halted", "unknown", "ready", "superseded":
		return true
	}
	return false
}
func (s *store) reconcile() error {
	rows, err := s.list("")
	if err != nil {
		return err
	}
	for _, r := range rows {
		if !terminal(r.State) {
			r.State = "unknown"
			r.Error = "service restarted before a terminal result; no action was replayed"
			r.Observations = append(r.Observations, Observation{time.Now().UTC(), r.State, r.Error})
			if err = s.save(&r); err != nil {
				return err
			}
		}
	}
	return nil
}
func (s *store) request(scope, key, fingerprint string) (Record, bool, error) {
	if key == "" || len(key) > 200 {
		return Record{}, false, fmt.Errorf("idempotency key must contain 1–200 characters")
	}
	var id, previous string
	err := s.db.QueryRow(`SELECT id,fingerprint FROM requests WHERE target=? AND scope=? AND key=?`, s.target, scope, key).Scan(&id, &previous)
	if errors.Is(err, sql.ErrNoRows) {
		return Record{}, false, nil
	}
	if err != nil {
		return Record{}, false, err
	}
	if previous != fingerprint {
		return Record{}, false, fmt.Errorf("idempotency key reused with different input")
	}
	r, err := s.get(id)
	return r, true, err
}
func (s *store) remember(scope, key, fp, id string) error {
	_, err := s.db.Exec(`INSERT INTO requests(target,scope,key,fingerprint,id) VALUES(?,?,?,?,?)`, s.target, scope, key, fp, id)
	return err
}
func (s *store) saveFile(f File) error {
	b, err := json.Marshal(f)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT INTO files(target,path,data) VALUES(?,?,?) ON CONFLICT(target,path) DO UPDATE SET data=excluded.data`, s.target, f.Path, string(b))
	return err
}
func (s *store) file(name string) (File, error) {
	var b string
	err := s.db.QueryRow(`SELECT data FROM files WHERE target=? AND path=?`, s.target, name).Scan(&b)
	if err != nil {
		return File{}, err
	}
	var f File
	err = json.Unmarshal([]byte(b), &f)
	return f, err
}
func (s *store) forgetFile(name string) error {
	_, err := s.db.Exec(`DELETE FROM files WHERE target=? AND path=?`, s.target, name)
	return err
}

func (s *store) listFiles() ([]File, error) {
	rows, err := s.db.Query(`SELECT data FROM files WHERE target=?`, s.target)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []File{}
	for rows.Next() {
		var b string
		var f File
		if err = rows.Scan(&b); err != nil {
			return nil, err
		}
		if err = json.Unmarshal([]byte(b), &f); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

func (s *store) saveProgramBlob(sum string, data []byte) error {
	if sum == "" || len(data) == 0 {
		return errors.New("program blob requires non-empty sha256 and data")
	}
	_, err := s.db.Exec(
		`INSERT INTO program_blobs(sha256,data,bytes,created_at) VALUES(?,?,?,?) ON CONFLICT(sha256) DO NOTHING`,
		sum, data, len(data), time.Now().UTC().Format(time.RFC3339Nano),
	)
	return err
}

func (s *store) programBlob(sum string) ([]byte, error) {
	if sum == "" {
		return nil, sql.ErrNoRows
	}
	var data []byte
	err := s.db.QueryRow(`SELECT data FROM program_blobs WHERE sha256=?`, sum).Scan(&data)
	if err != nil {
		return nil, err
	}
	return data, nil
}

func (s *store) deleteProgramBlobIfUnreferenced(sum string) error {
	if sum == "" {
		return nil
	}
	pattern := "%" + sum + "%"
	var recRefs int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM records WHERE kind != 'operation' AND data LIKE ?`, pattern).Scan(&recRefs); err != nil {
		return err
	}
	if recRefs > 0 {
		return nil
	}
	var settingRefs int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM settings WHERE data LIKE ?`, pattern).Scan(&settingRefs); err != nil {
		return err
	}
	if settingRefs > 0 {
		return nil
	}
	_, err := s.db.Exec(`DELETE FROM program_blobs WHERE sha256=?`, sum)
	return err
}

func (s *store) setting(key string, value any) error {
	var b string
	if err := s.db.QueryRow(`SELECT data FROM settings WHERE target=? AND key=?`, s.target, key).Scan(&b); err != nil {
		return err
	}
	return json.Unmarshal([]byte(b), value)
}
func (s *store) setSetting(key string, value any) error {
	b, err := json.Marshal(value)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT INTO settings(target,key,data) VALUES(?,?,?) ON CONFLICT(target,key) DO UPDATE SET data=excluded.data`, s.target, key, b)
	return err
}
