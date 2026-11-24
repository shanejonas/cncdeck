package carvera

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"cncdeck/firmware"
	"cncdeck/protocol"
)

// Root-file compression aliases observed in official 1.0.8 and community
// 2.0.0c/2.2.0c sources. The firmware's gcodes-relative helper truncates the
// first two basename characters for these root paths.
var firmwareCompressedNames = map[string]string{
	"config.txt": "nfig.txt", "config.default": "nfig.default",
	"custom_tool_slots.txt": "stom_tool_slots.txt", "cartesian_nm.grid": "rtesian_nm.grid",
	"flex_compensation.dat": "ex_compensation.dat", "on_boot.gcode": "_boot.gcode",
	"firmware.bin": "rmware.bin",
}

var firmwareBackupNames = []string{"config.txt", "config.default", "custom_tool_slots.txt", "cartesian_nm.grid", "flex_compensation.dat", "on_boot.gcode"}

type FirmwareCheck struct {
	firmware.Update
	Identity map[string]string `json:"identity"`
	Pending  []Record          `json:"pending_installations"`
}

func (c *Controller) firmwareClient() firmware.Client {
	if c.cfg.FirmwareClient != nil {
		return *c.cfg.FirmwareClient
	}
	return firmware.Client{}
}

func (c *Controller) CheckFirmware(ctx context.Context, source firmware.Source) (FirmwareCheck, error) {
	r, err := c.firmwareClient().Resolve(ctx, source, "")
	if err != nil {
		return FirmwareCheck{}, err
	}
	id, err := c.Identity(ctx)
	if err != nil {
		return FirmwareCheck{}, err
	}
	all, err := c.FirmwareOperations()
	if err != nil {
		return FirmwareCheck{}, err
	}
	pending := []Record{}
	for _, op := range all {
		if op.State == "unknown" || !terminal(op.State) {
			pending = append(pending, op)
		}
	}
	return FirmwareCheck{Update: firmware.Compare(id["version"], r), Identity: id, Pending: pending}, nil
}

func (c *Controller) DownloadFirmware(ctx context.Context, source firmware.Source, version string) (firmware.Artifact, error) {
	return c.firmwareClient().Download(ctx, c.cfg.FirmwareDirectory, source, version)
}

func (c *Controller) FirmwareOperations() ([]Record, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	all, err := c.store.list("operation")
	result := []Record{}
	for _, r := range all {
		if r.RequestedAction == "firmware-install" {
			result = append(result, r)
		}
	}
	return result, err
}

// VerifyFirmware resolves an interrupted installation using only observations.
// It never repeats an upload, publication, or reset. If publication was never
// attempted and the old identity remains, the operation can safely fail.
func (c *Controller) VerifyFirmware(ctx context.Context, id string) (Record, error) {
	if err := c.acquire(); err != nil {
		return Record{}, err
	}
	defer c.release()
	r, err := c.Record(id)
	if err != nil {
		return r, err
	}
	if r.RequestedAction != "firmware-install" {
		return r, errors.New("operation is not a firmware installation")
	}
	if r.State != "unknown" && r.State != "completed" {
		return r, nil
	}
	var result FirmwareResult
	if err := json.Unmarshal(r.Result, &result); err != nil {
		return r, err
	}
	after, err := c.Identity(ctx)
	if err != nil {
		return r, err
	}
	result.After = after
	result.ObservedProtocol = c.wireProtocol()
	if after["model"] == result.Before["model"] && strings.TrimPrefix(after["version"], "SIMULATOR-") == result.Artifact.Release.Version {
		result.BootImageMayBePresent = !c.bootImageAbsent(ctx)
		err = c.transition(id, "completed", "requested firmware observed during explicit verification", result)
	} else if r.State == "completed" {
		return r, errors.New("current firmware differs from this completed installation; its historical result was retained")
	} else if !result.BootImageMayBePresent {
		err = c.transition(id, "failed", "installation was interrupted before boot image publication; no action replayed", result)
	} else if after["model"] == result.Before["model"] && after["version"] == result.Before["version"] && c.bootImageAbsent(ctx) {
		result.BootImageMayBePresent = false
		err = c.transition(id, "failed", "old firmware observed and boot image absent during explicit inspection; no action replayed", result)
	} else {
		return r, errors.New("requested firmware is not confirmed; inspect the machine and pending boot image before further installation")
	}
	if err != nil {
		return r, err
	}
	return c.Record(id)
}

func (c *Controller) bootImageAbsent(ctx context.Context) bool {
	if c.authorize(listFirmware) != nil {
		return false
	}
	_, _, err := c.firmwareFiles(ctx)
	return err == nil
}

type FirmwareInstall struct {
	Artifact           string `json:"artifact"`
	ExpectedVersion    string `json:"expected_version"`
	AfterProtocol      string `json:"after_protocol"`
	AllowStartupMotion bool   `json:"allow_startup_motion"`
}

type FirmwareResult struct {
	Artifact              firmware.Artifact `json:"artifact"`
	Before                map[string]string `json:"before,omitempty"`
	After                 map[string]string `json:"after,omitempty"`
	BackupDirectory       string            `json:"backup_directory,omitempty"`
	StagedFile            string            `json:"staged_file,omitempty"`
	BootImageMayBePresent bool              `json:"boot_image_may_be_present"`
	ResetAttempted        bool              `json:"reset_attempted"`
	AfterProtocol         string            `json:"after_protocol"`
	ObservedProtocol      string            `json:"observed_protocol,omitempty"`
}

// InstallFirmware is an explicit maintenance operation. Reset can trigger the
// firmware's own homing/startup program even though direct hardware motion is off.
func (c *Controller) InstallFirmware(ctx context.Context, q FirmwareInstall, key string) (Record, error) {
	if err := c.authorize(resetFirmware); err != nil {
		return Record{}, err
	}
	if !q.AllowStartupMotion {
		return Record{}, errors.New("firmware installation resets the machine and may home axes or run startup G-code; allow_startup_motion must be explicit")
	}
	if _, _, err := firmware.ParseVersion(q.ExpectedVersion); err != nil {
		return Record{}, err
	}
	if q.AfterProtocol != "legacy" && q.AfterProtocol != "framed" {
		return Record{}, errors.New("after_protocol must explicitly select legacy or framed for reconnection")
	}
	fpBytes, _ := json.Marshal(q)
	fp := string(fpBytes)
	c.mu.Lock()
	defer c.mu.Unlock()
	if r, ok, err := c.store.request("firmware-install", key, fp); ok || err != nil {
		return r, err
	}
	a, data, err := firmware.Load(c.cfg.FirmwareDirectory, q.Artifact)
	if err != nil {
		return Record{}, err
	}
	if !a.PublisherDigestVerified {
		return Record{}, errors.New("installation requires a release asset with a publisher SHA-256 digest; this download has only a local checksum")
	}
	if strings.TrimPrefix(q.ExpectedVersion, "SIMULATOR-") == a.Release.Version {
		return Record{}, errors.New("requested firmware is already installed; reinstall cannot be verified by a version change")
	}
	all, err := c.store.list("operation")
	if err != nil {
		return Record{}, err
	}
	for _, r := range all {
		if r.RequestedAction == "firmware-install" && (r.State == "unknown" || !terminal(r.State)) {
			return Record{}, errors.New("an unfinished or uncertain firmware installation requires inspection before another installation")
		}
	}
	if err := c.acquire(); err != nil {
		return Record{}, err
	}
	r := Record{ID: newID(), Kind: "operation", State: "accepted", RequestedAction: "firmware-install", SHA256: a.ID}
	r.Result, _ = json.Marshal(FirmwareResult{Artifact: a, AfterProtocol: q.AfterProtocol})
	if err := c.persist(&r); err != nil {
		c.release()
		return Record{}, err
	}
	if err := c.store.remember("firmware-install", key, fp, r.ID); err != nil {
		c.release()
		return Record{}, err
	}
	c.armedGeneration = 0
	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		defer c.release()
		c.installFirmware(r.ID, q, a, data)
	}()
	return r, nil
}

func (c *Controller) firmwareCommand(op intent, arg string) (string, error) {
	switch op {
	case listFirmware:
		if arg != "/sd" && arg != "/sd/.lz" && arg != "/sd/gcodes/.lz" {
			break
		}
		if c.wireProtocol() == "legacy" {
			return "ls -s -e " + arg, nil
		}
		return "ls -s " + arg, nil
	case readFirmware:
		allowed := arg == "/sd/firmware.bin"
		for _, name := range firmwareBackupNames {
			allowed = allowed || arg == "/sd/"+name
		}
		if allowed {
			return "download " + arg, nil
		}
	case publishFirmware:
		if err := c.validatePath(arg, false); err != nil {
			return "", err
		}
		f, err := c.store.file(arg)
		if err != nil || !f.Verified || path.Ext(arg) != ".bin" {
			return "", errors.New("firmware publication requires a verified owned binary")
		}
		command := "mv " + arg + " /sd/firmware.bin"
		if c.wireProtocol() == "legacy" {
			command += " -e"
		}
		return command, nil
	case resetFirmware:
		if arg == "" {
			return "reset", nil
		}
	}
	return "", errors.New("firmware maintenance path or command is not permitted")
}

func (c *Controller) firmwareListing(ctx context.Context, root string) (entries []FileEntry, err error) {
	ctx, cancel := c.timeout(ctx)
	defer cancel()
	err = c.session.transaction(ctx, func(t *transaction) error {
		if e := c.fresh(t); e != nil {
			return e
		}
		entries, err = c.listingAt(t, listFirmware, root)
		return err
	})
	return entries, err
}

func entryNamed(entries []FileEntry, name string) (FileEntry, bool) {
	for _, e := range entries {
		if strings.EqualFold(strings.TrimSuffix(e.Name, "/"), name) {
			return e, true
		}
	}
	return FileEntry{}, false
}

func (c *Controller) firmwareFiles(ctx context.Context) ([]FileEntry, []FileEntry, error) {
	root, err := c.firmwareListing(ctx, "/sd")
	if err != nil {
		return nil, nil, err
	}
	// Inspect both the natural sibling location and the aliases actually used
	// by the current firmware. Never rename over an existing compressed image.
	var compressed []FileEntry
	for _, dir := range []string{"/sd/.lz", "/sd/gcodes/.lz"} {
		entries, e := c.firmwareListing(ctx, dir)
		if errors.Is(e, errDirectory) {
			continue
		}
		if e != nil {
			return nil, nil, e
		}
		for _, entry := range entries {
			entry.Name = dir + "/" + entry.Name
			compressed = append(compressed, entry)
		}
	}
	if _, found := entryNamed(root, "firmware.bin"); found {
		return nil, nil, errors.New("firmware.bin already exists on the machine; refusing to replace a pending boot image")
	}
	for _, name := range []string{"/sd/.lz/firmware.bin", "/sd/gcodes/.lz/firmware.bin", "/sd/gcodes/.lz/rmware.bin"} {
		if _, found := entryNamed(compressed, name); found {
			return nil, nil, errors.New("compressed firmware image already exists; refusing to replace a pending boot image")
		}
	}

	return root, compressed, nil
}

func (c *Controller) firmwarePreflight(ctx context.Context, expected map[string]string, generation uint64) (map[string]string, error) {
	id, err := c.Identity(ctx)
	if err != nil {
		return id, err
	}
	if !strings.HasPrefix(id["model"], "CA1,") {
		return id, errors.New("firmware installer supports only Carvera Air (CA1)")
	}
	if id["version"] != expected["version"] || (expected["model"] != "" && id["model"] != expected["model"]) {
		return id, errors.New("machine identity or installed version changed")
	}
	raw, err := c.Diagnostic(ctx)
	if err != nil {
		return id, err
	}
	d, err := protocol.ParseDiagnostic(raw)
	if err != nil {
		return id, err
	}
	if d.SpindleOn == nil || *d.SpindleOn || d.LaserOn == nil || *d.LaserOn {
		return id, errors.New("firmware installation requires spindle and laser confirmed off")
	}
	s, err := c.Refresh(ctx)
	if err != nil {
		return id, err
	}
	if s.Generation != generation {
		return id, ErrDisconnected
	}
	if s.Stale || s.Report == nil || s.Report.State != "Idle" || len(s.Report.Spindle) == 0 || s.Report.Spindle[0] != 0 {
		return id, ErrBusy
	}
	return id, nil
}

type firmwareBackup struct {
	Remote   string `json:"remote"`
	Encoding string `json:"encoding"`
	Local    string `json:"local"`
	SHA256   string `json:"sha256"`
	Bytes    int    `json:"bytes"`
}

func (c *Controller) backupFirmware(ctx context.Context, dir string, root, compressed []FileEntry, identity map[string]string) error {
	return c.backupConfigurationFiles(ctx, dir, root, compressed, identity, readFirmware)
}
func (c *Controller) backupConfigurationFiles(ctx context.Context, dir string, root, compressed []FileEntry, identity map[string]string, op intent) error {
	if _, ok := entryNamed(root, "config.txt"); !ok {
		return errors.New("config.txt is missing; cannot back up machine configuration")
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0700); err != nil {
		return err
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		return err
	}
	var backups []firmwareBackup
	for _, name := range firmwareBackupNames {
		entry, exists := entryNamed(root, name)
		if !exists {
			continue
		}
		encoding, local, remote := "raw", name, "/sd/"+name
		alias := "/sd/gcodes/.lz/" + firmwareCompressedNames[name]
		if e, ok := entryNamed(compressed, alias); ok {
			entry, encoding, local, remote = e, "quicklz (opaque)", name+".lz", alias
		}
		if _, ok := entryNamed(compressed, "/sd/.lz/"+name); ok {
			return fmt.Errorf("unexpected compressed sibling for %s; inspect configuration storage before installation", name)
		}
		// Keep wire payloads private until this TCP connection ends. A late chunk
		// after a canceled transfer must not expose configuration credentials.
		c.session.redact.Store(true)
		b, err := c.downloadAs(ctx, "/sd/"+name, op)
		if err != nil {
			return err
		}
		if int64(len(b)) != entry.Size {
			return fmt.Errorf("backup size differs from listing for %s", name)
		}
		if err := privateFile(filepath.Join(dir, local), b); err != nil {
			return err
		}
		backups = append(backups, firmwareBackup{remote, encoding, local, fmt.Sprintf("%x", sha256.Sum256(b)), len(b)})
	}
	b, err := json.MarshalIndent(map[string]any{"identity": identity, "files": backups, "created_at": time.Now().UTC(), "limitations": "Selected SD files only; no EEPROM or automatic configuration migration/restore."}, "", "  ")
	if err != nil {
		return err
	}
	return privateFile(filepath.Join(dir, "manifest.json"), b)
}

func privateFile(name string, b []byte) error {
	f, err := os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	return errors.Join(err, f.Close())
}

func (c *Controller) installFirmware(id string, q FirmwareInstall, a firmware.Artifact, data []byte) {
	ctx, cancel := context.WithTimeout(c.ctx, 10*time.Minute)
	defer cancel()
	if c.sim != nil {
		c.sim.RegisterFirmware(a.ID, a.Release.Version, q.AfterProtocol)
	}
	result := FirmwareResult{Artifact: a, AfterProtocol: q.AfterProtocol}
	fail := func(err error) {
		state := "failed"
		if result.BootImageMayBePresent {
			state = "unknown"
		}
		_ = c.transition(id, state, err.Error(), result)
	}
	step := func(state, detail string) bool {
		return c.transition(id, state, detail, result) == nil
	}
	if !step("checking", "checking identity, stopped spindle and laser, and boot image path") {
		return
	}
	generation := c.session.snapshot().Generation
	before, err := c.firmwarePreflight(ctx, map[string]string{"version": q.ExpectedVersion}, generation)
	if err != nil {
		fail(err)
		return
	}
	result.Before = before
	root, compressed, err := c.firmwareFiles(ctx)
	if err != nil {
		fail(err)
		return
	}
	result.BackupDirectory, err = filepath.Abs(filepath.Join(c.cfg.FirmwareDirectory, "backups", id))
	if err != nil {
		fail(err)
		return
	}
	if !step("backing_up", "saving configuration files privately on the daemon host") {
		return
	}
	if err := c.backupFirmware(ctx, result.BackupDirectory, root, compressed, before); err != nil {
		fail(err)
		return
	}
	if !step("uploading", "uploading to a unique staging path and reading back exact bytes") {
		return
	}
	file, err := c.upload(ctx, "firmware.bin", data)
	result.StagedFile = file.Path
	if err != nil {
		fail(err)
		return
	}
	if _, err := c.firmwarePreflight(ctx, before, generation); err != nil {
		fail(err)
		return
	}
	if _, _, err := c.firmwareFiles(ctx); err != nil {
		fail(err)
		return
	}
	// Write the uncertain state before publication. A process crash or lost
	// acknowledgement must never cause an automatic repeat of mv or reset.
	result.BootImageMayBePresent = true
	if !step("publishing", "moving verified staging image to /sd/firmware.bin") {
		return
	}
	opCtx, opCancel := c.timeout(ctx)
	err = c.session.transaction(opCtx, func(t *transaction) error {
		if t.generation != generation {
			return ErrDisconnected
		}
		if err := c.simpleFile(t, publishFirmware, file.Path); err != nil {
			return err
		}
		_, err := readText(t, func(line string) bool { return line == "renamed "+file.Path+" to /sd/firmware.bin" })
		return err
	})
	opCancel()
	if err != nil {
		fail(err)
		return
	}
	readback, err := c.downloadAs(ctx, "/sd/firmware.bin", readFirmware)
	if err != nil {
		fail(err)
		return
	}
	if !bytes.Equal(readback, data) {
		fail(errors.New("boot image readback differs; do not reset or power cycle until inspected"))
		return
	}
	if _, err := c.firmwarePreflight(ctx, before, generation); err != nil {
		fail(err)
		return
	}
	result.ResetAttempted = true
	if !step("resetting", "sending reset once; firmware startup may move axes") {
		return
	}
	opCtx, opCancel = c.timeout(ctx)
	err = c.session.transaction(opCtx, func(t *transaction) error {
		if t.generation != generation {
			return ErrDisconnected
		}
		if err := c.fresh(t); err != nil {
			return err
		}
		// Only the next connection changes encoding. The current connection
		// continues to decode replies using the old protocol until it closes.
		c.session.mu.Lock()
		c.session.nextProtocol = q.AfterProtocol
		c.session.mu.Unlock()
		return c.dispatch(opCtx, t, resetFirmware, "")
	})
	opCancel()
	if err != nil {
		fail(err)
		return
	}
	if !step("reconnecting", "waiting for a new connection and the requested firmware version") {
		return
	}
	rebootCtx, rebootCancel := context.WithTimeout(ctx, c.cfg.FirmwareRebootTimeout)
	defer rebootCancel()
	for {
		select {
		case <-rebootCtx.Done():
			fail(fmt.Errorf("firmware reset outcome unconfirmed; reconnect using %s and inspect: %w", q.AfterProtocol, rebootCtx.Err()))
			return
		case <-time.After(100 * time.Millisecond):
		}
		s := c.session.snapshot()
		if !s.Connected || s.Generation <= generation {
			continue
		}
		after, err := c.Identity(rebootCtx)
		if err != nil {
			continue
		}
		result.After = after
		result.ObservedProtocol = c.wireProtocol()
		if after["model"] != before["model"] || strings.TrimPrefix(after["version"], "SIMULATOR-") != a.Release.Version {
			fail(errors.New("reconnected machine did not report the requested model and firmware version"))
			return
		}
		// A version change proves the running firmware, not that startup motion
		// finished or that configuration was migrated. Readiness must be checked.
		result.BootImageMayBePresent = !c.bootImageAbsent(rebootCtx)
		_ = c.transition(id, "completed", "requested firmware version observed after reconnect; inspect readiness before use", result)
		return
	}
}
