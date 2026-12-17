package server

import (
	"archive/zip"
	"context"
	"io"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"goretrieve/internal/rag"
)

// uploadJobSnapshot is the JSON view of an asynchronous upload job. While the
// job runs, entries move from pending to processing to passed/failed/skipped.
type uploadJobSnapshot struct {
	JobID      string             `json:"job_id"`
	Filename   string             `json:"filename"`
	Status     string             `json:"status"` // pending | running | completed | failed
	Entries    []rag.IngestEntry  `json:"entries"`
	Results    []rag.IngestResult `json:"results,omitempty"`
	Errors     []rag.IngestIssue  `json:"errors,omitempty"`
	Skipped    []rag.IngestIssue  `json:"skipped,omitempty"`
	Error      string             `json:"error,omitempty"`
	DurationMS int64              `json:"duration_ms,omitempty"`
}

type uploadJob struct {
	id       string
	filename string
	status   string
	entries  []rag.IngestEntry
	results  []rag.IngestResult
	errors   []rag.IngestIssue
	skipped  []rag.IngestIssue
	errMsg   string
	started  time.Time
	finished time.Time
}

type uploadJobStore struct {
	mu    sync.Mutex
	jobs  map[string]*uploadJob
	order []string
	seq   uint64
}

func newUploadJobStore() *uploadJobStore {
	return &uploadJobStore{jobs: make(map[string]*uploadJob)}
}

const maxRetainedUploadJobs = 100

func (s *uploadJobStore) create(filename string, entries []rag.IngestEntry) uploadJobSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seq++
	id := "upload_" + time.Now().Format("20060102150405") + "_" + itoa(s.seq)
	job := &uploadJob{
		id:       id,
		filename: filename,
		status:   "pending",
		entries:  append([]rag.IngestEntry(nil), entries...),
		started:  time.Now(),
	}
	s.jobs[id] = job
	s.order = append(s.order, id)
	s.pruneLocked()
	return s.snapshotLocked(job)
}

func itoa(n uint64) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}

func (s *uploadJobStore) pruneLocked() {
	for len(s.order) > maxRetainedUploadJobs {
		id := s.order[0]
		job := s.jobs[id]
		if job != nil && (job.status == "pending" || job.status == "running") {
			break
		}
		delete(s.jobs, id)
		s.order = s.order[1:]
	}
}

func (s *uploadJobStore) setRunning(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if job := s.jobs[id]; job != nil {
		job.status = "running"
	}
}

// updateEntry merges a progress update into the job's entry list. Pending
// entries are planned up front; nested archive entries and duplicates may be
// appended as they are discovered.
func (s *uploadJobStore) updateEntry(id string, upd rag.IngestEntry) {
	s.mu.Lock()
	defer s.mu.Unlock()
	job := s.jobs[id]
	if job == nil {
		return
	}
	idx := entryIndex(job.entries, upd, true)
	if idx < 0 {
		job.entries = append(job.entries, upd)
		return
	}
	cur := job.entries[idx]
	cur.Status = upd.Status
	if upd.Parser != "" {
		cur.Parser = upd.Parser
	}
	if upd.DocID != "" {
		cur.DocID = upd.DocID
	}
	if upd.Chunks != 0 {
		cur.Chunks = upd.Chunks
	}
	if upd.Tokens != 0 {
		cur.Tokens = upd.Tokens
	}
	if upd.Error != "" {
		cur.Error = upd.Error
	}
	if upd.Message != "" {
		cur.Message = upd.Message
	}
	if upd.Status == rag.IngestEntryPassed {
		cur.Error = ""
		cur.Message = ""
	}
	job.entries[idx] = cur
}

// entryIndex picks the entry a status update belongs to. For updates that
// usually happen while an entry is pending/processing, prefer those states so
// duplicate names in an archive do not overwrite an already-final entry.
func entryIndex(entries []rag.IngestEntry, upd rag.IngestEntry, preferOpen bool) int {
	var prefer []string
	switch upd.Status {
	case rag.IngestEntrySkipped, rag.IngestEntryProcessing:
		prefer = []string{rag.IngestEntryPending, rag.IngestEntryProcessing}
	case rag.IngestEntryFailed, rag.IngestEntryPassed:
		prefer = []string{rag.IngestEntryProcessing, rag.IngestEntryPending}
	default:
		prefer = []string{rag.IngestEntryPending, rag.IngestEntryProcessing}
	}
	for _, status := range prefer {
		for i := range entries {
			if entries[i].File == upd.File && entries[i].Status == status {
				return i
			}
		}
	}
	if preferOpen {
		// Exact file match on a final entry means a later duplicate entry with
		// the same name was not pre-planned; append it as a new node.
		return -1
	}
	for i := range entries {
		if entries[i].File == upd.File {
			return i
		}
	}
	return -1
}

func (s *uploadJobStore) finish(id string, batch *rag.IngestBatchResult, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	job := s.jobs[id]
	if job == nil {
		return
	}
	job.finished = time.Now()
	if err != nil {
		job.status = "failed"
		job.errMsg = err.Error()
		for i := range job.entries {
			if job.entries[i].Status == rag.IngestEntryPending || job.entries[i].Status == rag.IngestEntryProcessing {
				job.entries[i].Status = rag.IngestEntryFailed
				job.entries[i].Error = err.Error()
			}
		}
		s.pruneLocked()
		return
	}
	job.status = "completed"
	if batch != nil {
		job.results = append([]rag.IngestResult(nil), batch.Results...)
		job.errors = append([]rag.IngestIssue(nil), batch.Errors...)
		job.skipped = append([]rag.IngestIssue(nil), batch.Skipped...)
		for _, res := range batch.Results {
			s.applyFinalEntryLocked(job, rag.IngestEntry{
				File: res.FilePath, Status: rag.IngestEntryPassed, Parser: res.ParseEngine,
				DocID: res.DocID, Chunks: res.Chunks, Tokens: res.Tokens,
			})
		}
		for _, issue := range batch.Errors {
			s.applyFinalEntryLocked(job, rag.IngestEntry{
				File: issue.File, Status: rag.IngestEntryFailed, Error: issue.Message,
			})
		}
		for _, issue := range batch.Skipped {
			s.applyFinalEntryLocked(job, rag.IngestEntry{
				File: issue.File, Status: rag.IngestEntrySkipped, Message: issue.Message,
			})
		}
	}
	for i := range job.entries {
		if job.entries[i].Status == rag.IngestEntryPending || job.entries[i].Status == rag.IngestEntryProcessing {
			job.entries[i].Status = rag.IngestEntryFailed
			job.entries[i].Error = "entry was not processed"
		}
	}
	s.pruneLocked()
}

func (s *uploadJobStore) applyFinalEntryLocked(job *uploadJob, upd rag.IngestEntry) {
	idx := -1
	// Prefer an open entry with this file name.
	for _, status := range []string{rag.IngestEntryProcessing, rag.IngestEntryPending} {
		for i := range job.entries {
			if job.entries[i].File == upd.File && job.entries[i].Status == status {
				idx = i
				break
			}
		}
		if idx >= 0 {
			break
		}
	}
	if idx < 0 {
		// Already finalized via progress event, or a new node (e.g. nested zip).
		for i := range job.entries {
			if job.entries[i].File == upd.File && job.entries[i].Status == upd.Status {
				idx = i
				break
			}
		}
		if idx < 0 {
			for i := range job.entries {
				if job.entries[i].File == upd.File {
					idx = i
					break
				}
			}
		}
	}
	if idx < 0 {
		job.entries = append(job.entries, upd)
		return
	}
	cur := job.entries[idx]
	cur.Status = upd.Status
	if upd.Parser != "" {
		cur.Parser = upd.Parser
	}
	if upd.DocID != "" {
		cur.DocID = upd.DocID
	}
	if upd.Chunks != 0 {
		cur.Chunks = upd.Chunks
	}
	if upd.Tokens != 0 {
		cur.Tokens = upd.Tokens
	}
	if upd.Error != "" {
		cur.Error = upd.Error
	}
	if upd.Message != "" {
		cur.Message = upd.Message
	}
	if upd.Status == rag.IngestEntryPassed {
		cur.Error = ""
		cur.Message = ""
	}
	job.entries[idx] = cur
}

func (s *uploadJobStore) snapshot(id string) (uploadJobSnapshot, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	job := s.jobs[id]
	if job == nil {
		return uploadJobSnapshot{}, false
	}
	return s.snapshotLocked(job), true
}

func (s *uploadJobStore) snapshotLocked(job *uploadJob) uploadJobSnapshot {
	snap := uploadJobSnapshot{
		JobID:    job.id,
		Filename: job.filename,
		Status:   job.status,
		Entries:  append([]rag.IngestEntry(nil), job.entries...),
		Results:  append([]rag.IngestResult(nil), job.results...),
		Errors:   append([]rag.IngestIssue(nil), job.errors...),
		Skipped:  append([]rag.IngestIssue(nil), job.skipped...),
		Error:    job.errMsg,
	}
	if !job.finished.IsZero() {
		snap.DurationMS = job.finished.Sub(job.started).Milliseconds()
	}
	return snap
}

// planUploadEntries lists top-level archive entries so the UI can render
// pending nodes before processing starts. Nested archives are expanded live.
func planUploadEntries(srcPath, displayName string) []rag.IngestEntry {
	zr, err := zip.OpenReader(srcPath)
	if err != nil {
		return []rag.IngestEntry{{File: displayName, Status: rag.IngestEntryPending}}
	}
	defer zr.Close()
	entries := make([]rag.IngestEntry, 0, len(zr.File))
	sawFile := false
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		clean := path.Clean(strings.ReplaceAll(f.Name, "\\", "/"))
		if clean == "." || clean == "" {
			continue
		}
		sawFile = true
		if strings.EqualFold(path.Ext(clean), ".zip") {
			// Nested entries are discovered while the archive is parsed.
			continue
		}
		entries = append(entries, rag.IngestEntry{
			File:   displayName + "!" + clean,
			Status: rag.IngestEntryPending,
		})
	}
	if !sawFile {
		return []rag.IngestEntry{{File: displayName, Status: rag.IngestEntryPending}}
	}
	return entries
}

// saveUploadTemp persists an uploaded multipart file under a safe name so the
// background job can parse it with the right extension routing hints.
func saveUploadTemp(r io.Reader, displayName string) (string, error) {
	dir, err := os.MkdirTemp("", "goretrieve-job-*")
	if err != nil {
		return "", err
	}
	tmpPath := filepath.Join(dir, rag.SanitizeFilename(displayName))
	out, err := os.Create(tmpPath)
	if err != nil {
		os.RemoveAll(dir)
		return "", err
	}
	if _, err := io.Copy(out, r); err != nil {
		out.Close()
		os.RemoveAll(dir)
		return "", err
	}
	if err := out.Close(); err != nil {
		os.RemoveAll(dir)
		return "", err
	}
	return tmpPath, nil
}

func startUploadJob(store *uploadJobStore, engine *rag.Engine, tmpPath, displayName string, opts rag.IngestOptions) uploadJobSnapshot {
	entries := planUploadEntries(tmpPath, displayName)
	snap := store.create(displayName, entries)
	jobID := snap.JobID
	opts.OnEntry = func(entry rag.IngestEntry) {
		store.updateEntry(jobID, entry)
	}
	go func() {
		defer os.RemoveAll(filepath.Dir(tmpPath))
		store.setRunning(jobID)
		start := time.Now()
		slog.Info("upload job started", "job_id", jobID, "filename", displayName, "entries", len(entries))
		batch, err := engine.IngestFile(context.Background(), tmpPath, displayName, opts)
		store.finish(jobID, batch, err)
		if err != nil {
			slog.Error("upload job failed", "job_id", jobID, "filename", displayName, "duration_ms", time.Since(start).Milliseconds(), "error", err)
			return
		}
		slog.Info("upload job finished",
			"job_id", jobID,
			"filename", displayName,
			"documents", len(batch.Results),
			"errors", len(batch.Errors),
			"skipped", len(batch.Skipped),
			"duration_ms", time.Since(start).Milliseconds(),
		)
	}()
	return snap
}
