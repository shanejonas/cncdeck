package carvera

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"cncdeck/protocol"
)

const MaxFileBytes = 32 * 1024 * 1024

var errDirectory = errors.New("directory listing rejected by firmware")

type FileEntry struct {
	Name     string `json:"name"`
	Size     int64  `json:"size"`
	Modified string `json:"modified"`
}

func (c *Controller) listing(t *transaction) ([]FileEntry, error) {
	return c.listingAt(t, listFiles, c.cfg.Directory)
}
func (c *Controller) listingAt(t *transaction, op intent, root string) ([]FileEntry, error) {
	if err := c.dispatch(t.ctx, t, op, root); err != nil {
		return nil, err
	}
	var data strings.Builder
	for {
		f, err := t.next()
		if err != nil {
			return nil, err
		}
		if c.wireProtocol() == "legacy" && f.Type == protocol.Text {
			f.Type = protocol.ListData
		}
		switch f.Type {
		case protocol.ListData:
			if data.Len()+len(f.Data) > 1024*1024 {
				return nil, errors.New("directory response too large")
			}
			data.Write(f.Data)
		case protocol.ListError:
			return nil, errDirectory
		case protocol.ListEnd:
			out := []FileEntry{}
			for _, line := range strings.Split(data.String(), "\n") {
				fields := strings.Fields(strings.TrimSpace(line))
				if len(fields) == 0 {
					continue
				}
				if len(fields) != 3 {
					return nil, fmt.Errorf("malformed directory entry %q", line)
				}
				size, e := strconv.ParseInt(fields[1], 10, 64)
				if e != nil || size < 0 {
					return nil, errors.New("invalid file size")
				}
				out = append(out, FileEntry{strings.ReplaceAll(fields[0], "\x01", " "), size, fields[2]})
			}
			return out, nil
		}
	}
}
func (c *Controller) ListFiles(ctx context.Context) ([]FileEntry, error) {
	if err := c.authorize(listFiles); err != nil {
		return nil, err
	}
	ctx, cancel := c.timeout(ctx)
	defer cancel()
	var out []FileEntry
	err := c.session.transaction(ctx, func(t *transaction) error {
		if e := c.fresh(t); e != nil {
			return e
		}
		var e error
		out, e = c.listing(t)
		return e
	})
	return out, err
}
func (c *Controller) simpleFile(t *transaction, op intent, name string) error {
	if err := c.fresh(t); err != nil {
		return err
	}
	if err := c.dispatch(t.ctx, t, op, name); err != nil {
		return err
	}
	for {
		f, e := t.next()
		if e != nil {
			return e
		}
		if f.Type == protocol.ListError {
			return errors.New("file operation rejected")
		}
		if f.Type == protocol.ListEnd {
			if c.wireProtocol() == "legacy" && op == makeDirectory {
				_, err := readText(t, func(line string) bool { return strings.HasPrefix(line, "created directory ") })
				return err
			}
			return nil
		}
	}
}
func (c *Controller) Upload(ctx context.Context, name string, data []byte) (File, error) {
	if err := c.authorize(uploadFile); err != nil {
		return File{}, err
	}
	if err := c.acquire(); err != nil {
		return File{}, err
	}
	defer c.release()
	return c.upload(ctx, name, data)
}
// transferTimeout returns the wall-clock deadline for a single upload or
// download transfer of sizeBytes: 2 minutes base plus 1 second per 8 KB
// (handling 4+ MB programs over Carvera Air Wi-Fi XMODEM without timing out,
// capped at 30 minutes). Per-packet stall timeouts remain 2 s x 3 retries.
func transferTimeout(sizeBytes int) time.Duration {
	const (
		minTimeout = 2 * time.Minute
		maxTimeout = 30 * time.Minute
	)
	if sizeBytes <= 0 {
		return minTimeout
	}
	scaled := minTimeout + time.Duration(sizeBytes/8192)*time.Second
	if scaled > maxTimeout {
		return maxTimeout
	}
	return scaled
}

func (c *Controller) stagedSDPath(sumHex, name string) (string, error) {
	if !isHexSHA256(sumHex) {
		return "", errors.New("invalid program sha256")
	}
	if path.Base(name) != name {
		return "", errors.New("supply a filename, not a path")
	}
	if err := c.validatePath(c.cfg.Directory+"/"+name, false); err != nil {
		return "", err
	}
	extension := path.Ext(name)
	if len(extension) > 8 {
		return "", errors.New("filename extension exceeds 8 characters")
	}
	remote := c.cfg.Directory + "/" + sumHex[:24] + extension
	if c.wireProtocol() == "legacy" && len(remote) > 63 {
		return "", errors.New("legacy file paths must fit in 63 characters; choose a shorter dedicated directory")
	}
	if err := c.validatePath(remote, false); err != nil {
		return "", err
	}
	return remote, nil
}

// stageProgramToSD uploads data to the deterministic SD execution cache path if
// not already present and verified on SD, returning the verified readback bytes.
func (c *Controller) stageProgramToSD(ctx context.Context, remote string, data []byte, onStage func(stage string, bytesDone, totalBytes int, pct float64)) ([]byte, error) {
	if len(data) == 0 || len(data) > MaxFileBytes {
		return nil, fmt.Errorf("file must contain 1–%d bytes", MaxFileBytes)
	}
	if err := c.validatePath(remote, false); err != nil {
		return nil, err
	}
	sum := sha256.Sum256(data)
	sumHex := fmt.Sprintf("%x", sum)
	file := File{Path: remote, SHA256: sumHex, Bytes: len(data)}

	// Always record file ownership in SQLite before any rm/download/upload so
	// recovery deletes and readback verification are authorized even after DB resets.
	c.mu.Lock()
	saveErr := c.store.saveFile(file)
	c.mu.Unlock()
	if saveErr != nil {
		return nil, saveErr
	}

	reuploaded := false
	for attempt := 0; attempt < 2; attempt++ {
		alreadyOnSD := false
		uploadCtx, cancelUpload := context.WithTimeout(ctx, transferTimeout(len(data)))
		err := c.session.transaction(uploadCtx, func(t *transaction) error {
			if err := c.fresh(t); err != nil {
				return err
			}
			entries, err := c.listing(t)
			if errors.Is(err, errDirectory) {
				if err = c.simpleFile(t, makeDirectory, c.cfg.Directory); err != nil {
					return err
				}
				entries, err = c.listing(t)
			}
			if err != nil {
				return err
			}
			foundOnSD := false
			sizeMatches := false
			for _, entry := range entries {
				if strings.EqualFold(entry.Name, path.Base(remote)) {
					foundOnSD = true
					sizeMatches = entry.Size == int64(len(data))
					break
				}
			}
			if foundOnSD && sizeMatches && attempt == 0 {
				alreadyOnSD = true
				return nil
			}
			if foundOnSD {
				// Delete stale, truncated, or mismatched SD cache file before re-uploading.
				if err = c.simpleFile(t, deleteFile, remote); err != nil {
					return err
				}
				reuploaded = true
			}
			if onStage != nil {
				onStage("uploading_sd", 0, len(data), 10)
			}
			if err = c.fresh(t); err != nil {
				return err
			}
			return c.uploadWire(t, remote, data)
		})
		cancelUpload()
		if err != nil {
			return nil, err
		}

		// Read back from SD and verify byte-for-byte against the DB system of record.
		var lastReportedPct float64 = -10
		var lastReportedAt time.Time
		basePct := 0.0
		spanPct := 90.0
		if !alreadyOnSD {
			basePct = 50.0
			spanPct = 40.0
			if onStage != nil {
				onStage("verifying_sd", 0, len(data), basePct)
			}
		} else if onStage != nil {
			onStage("verifying_sd", 0, len(data), 0)
		}
		readback, err := c.downloadWithProgress(ctx, remote, func(received, total int) {
			if total <= 0 || onStage == nil {
				return
			}
			pct := basePct + (float64(received)/float64(total))*spanPct
			if pct > 90 {
				pct = 90
			}
			now := time.Now()
			if pct-lastReportedPct >= 4 || now.Sub(lastReportedAt) >= 400*time.Millisecond || received >= total {
				lastReportedPct = pct
				lastReportedAt = now
				onStage("verifying_sd", received, total, pct)
			}
		})
		if err != nil {
			return nil, err
		}
		if bytes.Equal(data, readback) {
			file.Verified = true
			c.mu.Lock()
			_ = c.store.saveFile(file)
			c.mu.Unlock()
			c.cacheFileContent(sumHex, data)
			return readback, nil
		}
		if attempt == 0 && !reuploaded {
			// Cached SD file had the right size but mismatched bytes; delete and re-upload once.
			continue
		}
		return nil, errors.New("job content changed since preparation")
	}
	return nil, errors.New("job content changed since preparation")
}

func (c *Controller) upload(ctx context.Context, name string, data []byte) (File, error) {
	if len(data) == 0 || len(data) > MaxFileBytes {
		return File{}, fmt.Errorf("file must contain 1–%d bytes", MaxFileBytes)
	}
	if path.Base(name) != name {
		return File{}, errors.New("supply a filename, not a path")
	}
	if err := c.validatePath(c.cfg.Directory+"/"+name, false); err != nil {
		return File{}, err
	}
	extension := path.Ext(name)
	if len(extension) > 8 {
		return File{}, errors.New("filename extension exceeds 8 characters")
	}
	remote := c.cfg.Directory + "/" + newID()[:24] + extension
	if c.wireProtocol() == "legacy" && len(remote) > 63 {
		return File{}, errors.New("legacy file paths must fit in 63 characters; choose a shorter dedicated directory")
	}
	if err := c.validatePath(remote, false); err != nil {
		return File{}, err
	}
	sum := sha256.Sum256(data)
	file := File{Path: remote, SHA256: fmt.Sprintf("%x", sum), Bytes: len(data)}
	uploadCtx, cancelUpload := context.WithTimeout(ctx, transferTimeout(len(data)))
	err := c.session.transaction(uploadCtx, func(t *transaction) error {
		if err := c.fresh(t); err != nil {
			return err
		}
		entries, err := c.listing(t)
		if errors.Is(err, errDirectory) {
			if err = c.simpleFile(t, makeDirectory, c.cfg.Directory); err != nil {
				return err
			}
			entries, err = c.listing(t)
		}
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if strings.EqualFold(entry.Name, path.Base(remote)) {
				return errors.New("refusing to overwrite an existing file")
			}
		}
		// Persist ownership before sending the transfer, including uncertain artifacts.
		if err = c.store.saveFile(file); err != nil {
			return err
		}
		if err = c.fresh(t); err != nil {
			return err
		}
		return c.uploadWire(t, remote, data)
	})
	cancelUpload()
	if err != nil {
		return file, err
	}
	// Readback gets its own transfer budget rather than sharing uploadCtx.
	readback, err := c.download(ctx, remote)
	if err != nil {
		return file, err
	}
	if !bytes.Equal(data, readback) {
		return file, errors.New("remote readback differs from uploaded bytes")
	}
	file.Verified = true
	if err = c.store.saveFile(file); err != nil {
		return file, err
	}
	c.cacheFileContent(file.SHA256, data)
	c.Events.Publish("file_verified", file)
	return file, nil
}

func isHexSHA256(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if !((ch >= '0' && ch <= '9') || (ch >= 'a' && ch <= 'f')) {
			return false
		}
	}
	return true
}

func (c *Controller) fileCacheDir() string {
	db := strings.TrimSpace(c.cfg.Database)
	if db == "" || db == ":memory:" || strings.HasPrefix(db, "file:") {
		return ""
	}
	return filepath.Join(filepath.Dir(db), "file-cache")
}

func (c *Controller) cacheFileContent(sum string, data []byte) {
	dir := c.fileCacheDir()
	if dir == "" || !isHexSHA256(sum) || len(data) == 0 || len(data) > MaxFileBytes {
		return
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	dst := filepath.Join(dir, sum)
	tmp := dst + ".tmp." + newID()
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
	}
}

func (c *Controller) cachedFileContent(sum string) ([]byte, bool) {
	dir := c.fileCacheDir()
	if dir == "" || !isHexSHA256(sum) {
		return nil, false
	}
	data, err := os.ReadFile(filepath.Join(dir, sum))
	if err != nil || len(data) == 0 || len(data) > MaxFileBytes {
		return nil, false
	}
	got := fmt.Sprintf("%x", sha256.Sum256(data))
	if got != sum {
		return nil, false
	}
	return data, true
}
func (c *Controller) transferBegin() { c.transferMu.Lock(); c.transfer = true; c.transferMu.Unlock() }
func (c *Controller) transferEnd(t *transaction, err *error) {
	if *err != nil {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		if c.wireProtocol() == "legacy" {
			_ = c.session.writeBytes(ctx, t.generation, []byte{0x16, 0x16})
		} else {
			_ = c.session.write(ctx, t.generation, protocol.Frame{Type: protocol.FileCancel, Data: []byte("ok\r\n")})
		}
		cancel()
		c.session.mu.Lock()
		conn := c.session.conn
		c.session.mu.Unlock()
		if conn != nil {
			c.session.drop(conn, *err)
		}
	}
	c.transferMu.Lock()
	c.transfer = false
	c.transferMu.Unlock()
	c.session.mu.Lock()
	c.session.legacyTransfer = false
	c.session.mu.Unlock()
}
func (t *transaction) nextTransfer() (protocol.Frame, error) {
	select {
	case <-t.ctx.Done():
		return protocol.Frame{}, t.ctx.Err()
	case r := <-t.replies:
		return r.frame, r.err
	case <-time.After(2 * time.Second):
		return protocol.Frame{}, errPacketTimeout
	}
}

var errPacketTimeout = errors.New("transfer packet timeout")

func (c *Controller) uploadWire(t *transaction, name string, data []byte) (err error) {
	if c.wireProtocol() == "legacy" {
		return c.uploadLegacy(t, name, data)
	}
	c.transferBegin()
	defer c.transferEnd(t, &err)
	if err = c.dispatch(t.ctx, t, uploadFile, name); err != nil {
		return err
	}
	// The firmware enters its transfer reader asynchronously. Only metadata and
	// numbered packets may be retried; never repeat the upload command.
	checksum := md5.Sum(data)
	last := protocol.Frame{Type: protocol.FileMD5, Data: []byte(fmt.Sprintf("%x", checksum))}
	if err = t.send(last); err != nil {
		return err
	}
	packets := uint32((len(data) + 8191) / 8192)
	highest := uint32(0)
	retries := 0
	ended := false
	var text string
	for {
		f, e := t.nextTransfer()
		if errors.Is(e, errPacketTimeout) {
			retries++
			if retries > 3 {
				return e
			}
			if e = t.send(last); e != nil {
				return e
			}
			continue
		}
		if e != nil {
			return e
		}
		switch f.Type {
		case protocol.Status:
			r, e := protocol.ParseReport(string(f.Data))
			if e == nil && r.State == "Alarm" {
				return errors.New("alarm during upload; transfer interrupted")
			}
		case protocol.FileCancel:
			return errors.New("firmware canceled upload")
		case protocol.FileMD5:
			retries++
			last = protocol.Frame{Type: protocol.FileMD5, Data: []byte(fmt.Sprintf("%x", checksum))}
			if err = t.send(last); err != nil {
				return err
			}
		case protocol.FileView:
			b := make([]byte, 6)
			binary.BigEndian.PutUint32(b, packets)
			binary.BigEndian.PutUint16(b[4:], 8192)
			last = protocol.Frame{Type: protocol.FileView, Data: b}
			if err = t.send(last); err != nil {
				return err
			}
		case protocol.FileRetry:
			retries++
			if err = t.send(last); err != nil {
				return err
			}
		case protocol.FileData:
			if len(f.Data) != 4 {
				return errors.New("invalid upload sequence request")
			}
			seq := binary.BigEndian.Uint32(f.Data)
			if seq == 0 || seq > packets || seq > highest+1 {
				return errors.New("out-of-order upload request")
			}
			if seq <= highest {
				retries++
			} else {
				highest = seq
				retries = 0
			}
			start := int(seq-1) * 8192
			b := append(append([]byte(nil), f.Data...), data[start:min(start+8192, len(data))]...)
			last = protocol.Frame{Type: protocol.FileData, Data: b}
			if err = t.send(last); err != nil {
				return err
			}
		case protocol.FileEnd:
			if highest != packets {
				return errors.New("premature upload completion")
			}
			ended = true
		case protocol.Text:
			text += string(f.Data)
			if len(text) > 16384 {
				return errors.New("transfer response too large")
			}
			if strings.Contains(strings.ToLower(text), "error:") || strings.Contains(strings.ToLower(text), "alarm:") {
				return errors.New(strings.TrimSpace(text))
			}
			if ended && strings.Contains(text, "upload success") {
				return nil
			}
		}
		if retries > 3 {
			return errors.New("upload retry limit exceeded")
		}
	}
}
func (c *Controller) Download(ctx context.Context, name string) ([]byte, error) {
	if err := c.authorize(downloadFile); err != nil {
		return nil, err
	}
	if err := c.validatePath(name, false); err != nil {
		return nil, err
	}
	owned, ownedErr := c.store.file(name)
	if ownedErr == nil && owned.Verified && owned.SHA256 != "" {
		if cached, ok := c.cachedFileContent(owned.SHA256); ok {
			return cached, nil
		}
	}
	if err := c.acquire(); err != nil {
		return nil, err
	}
	defer c.release()
	data, err := c.download(ctx, name)
	if err == nil && ownedErr == nil && owned.SHA256 != "" {
		if fmt.Sprintf("%x", sha256.Sum256(data)) == owned.SHA256 {
			c.cacheFileContent(owned.SHA256, data)
		}
	}
	return data, err
}
func (c *Controller) download(ctx context.Context, name string) ([]byte, error) {
	return c.downloadAsWithProgress(ctx, name, downloadFile, nil)
}
func (c *Controller) downloadWithProgress(ctx context.Context, name string, onProgress func(received, total int)) ([]byte, error) {
	return c.downloadAsWithProgress(ctx, name, downloadFile, onProgress)
}
func (c *Controller) downloadAs(ctx context.Context, name string, op intent) (data []byte, err error) {
	return c.downloadAsWithProgress(ctx, name, op, nil)
}
func (c *Controller) downloadAsWithProgress(ctx context.Context, name string, op intent, onProgress func(received, total int)) (data []byte, err error) {
	if err := c.authorize(op); err != nil {
		return nil, err
	}
	if op == readConfiguration {
		if _, err := configurationCommand(op, name, c.wireProtocol()); err != nil {
			return nil, err
		}
		c.session.redact.Store(true)
	}
	if op == readFirmware {
		if _, err := c.firmwareCommand(op, name); err != nil {
			return nil, err
		}
	}
	expectedBytes := 0
	if op == downloadFile {
		if err = c.validatePath(name, false); err != nil {
			return nil, err
		}
		owned, fileErr := c.store.file(name)
		if fileErr != nil {
			return nil, fmt.Errorf("file not owned: %w", fileErr)
		}
		expectedBytes = owned.Bytes
	}
	ctx, cancel := context.WithTimeout(ctx, transferTimeout(expectedBytes))
	defer cancel()
	err = c.session.transaction(ctx, func(t *transaction) (err error) {
		if err = c.fresh(t); err != nil {
			return err
		}
		if c.wireProtocol() == "legacy" {
			data, err = c.downloadLegacy(t, name, op)
			return err
		}
		c.transferBegin()
		defer c.transferEnd(t, &err)
		if err = c.dispatch(ctx, t, op, name); err != nil {
			return err
		}
		var packets, next uint32
		var size uint16
		retries := 0
		stage := "md5"
		last := protocol.Frame{Type: protocol.FileMD5, Data: []byte("ok\r\n")}
		var text string
		for {
			f, e := t.nextTransfer()
			if errors.Is(e, errPacketTimeout) {
				retries++
				if retries > 3 {
					return e
				}
				if e = t.send(last); e != nil {
					return e
				}
				continue
			}
			if e != nil {
				return e
			}
			switch f.Type {
			case protocol.Status:
				r, e := protocol.ParseReport(string(f.Data))
				if e == nil && r.State == "Alarm" {
					return errors.New("alarm during download; transfer interrupted")
				}
			case protocol.FileCancel:
				return errors.New("firmware canceled download")
			case protocol.FileMD5:
				if stage != "md5" {
					continue
				}
				stage = "view"
				last = protocol.Frame{Type: protocol.FileView, Data: []byte("ok\r\n")}
				if err = t.send(last); err != nil {
					return err
				}
			case protocol.FileView:
				if stage != "view" {
					continue
				}
				if len(f.Data) != 6 {
					return errors.New("invalid file overview")
				}
				packets = binary.BigEndian.Uint32(f.Data)
				size = binary.BigEndian.Uint16(f.Data[4:])
				if size == 0 || size > 8192 || uint64(packets)*uint64(size) > MaxFileBytes {
					return errors.New("file overview exceeds bounds")
				}
				next = 1
				stage = "data"
				if packets == 0 {
					stage = "end"
					last = protocol.Frame{Type: protocol.FileEnd, Data: []byte("ok\r\n")}
				} else {
					last = packetRequest(next)
				}
				if err = t.send(last); err != nil {
					return err
				}
			case protocol.FileData:
				if stage != "data" {
					continue
				}
				if len(f.Data) < 4 || len(f.Data) > int(size)+4 {
					return errors.New("invalid download packet size")
				}
				seq := binary.BigEndian.Uint32(f.Data)
				if seq != next {
					retries++
					if retries > 3 {
						return errors.New("download sequence mismatch")
					}
					if err = t.send(last); err != nil {
						return err
					}
					continue
				}
				if seq < packets && len(f.Data) != int(size)+4 {
					return errors.New("short intermediate download packet")
				}
				data = append(data, f.Data[4:]...)
				if onProgress != nil {
					total := expectedBytes
					if total <= 0 {
						total = int(packets) * int(size)
					}
					onProgress(len(data), total)
				}
				next++
				retries = 0
				if seq == packets {
					stage = "end"
					last = protocol.Frame{Type: protocol.FileEnd, Data: []byte("ok\r\n")}
				} else {
					last = packetRequest(next)
				}
				if err = t.send(last); err != nil {
					return err
				}
			case protocol.FileEnd:
				if stage != "end" {
					return errors.New("premature download end")
				}
				stage = "success"
			case protocol.Text:
				text += string(f.Data)
				if len(text) > 16384 {
					return errors.New("transfer response too large")
				}
				if strings.Contains(strings.ToLower(text), "error:") || strings.Contains(strings.ToLower(text), "alarm:") {
					return errors.New(strings.TrimSpace(text))
				}
				if stage == "success" && strings.Contains(text, "download success") {
					return nil
				}
			}
		}
	})
	return data, err
}
func packetRequest(n uint32) protocol.Frame {
	b := make([]byte, 4)
	binary.BigEndian.PutUint32(b, n)
	return protocol.Frame{Type: protocol.FileData, Data: b}
}
func (c *Controller) Delete(ctx context.Context, name string) error {
	if err := c.authorize(deleteFile); err != nil {
		return err
	}
	if err := c.validatePath(name, false); err != nil {
		return err
	}
	if _, err := c.store.file(name); err != nil {
		return errors.New("cannot delete a file not created by this service")
	}
	if err := c.acquire(); err != nil {
		return err
	}
	defer c.release()
	ctx, cancel := c.timeout(ctx)
	defer cancel()
	if err := c.session.transaction(ctx, func(t *transaction) error { return c.simpleFile(t, deleteFile, name) }); err != nil {
		return err
	}
	return c.store.forgetFile(name)
}
