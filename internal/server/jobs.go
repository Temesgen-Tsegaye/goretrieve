package server

import (
	"archive/zip"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"goretrieve/internal/rag"
)

// uploadJobSnapshot is the JSON view of an asynchronous upload job. A job runs
// in two phases: "parse" (files/archive entries become sidecars) and "chunk"
// (parsed entries are chunked and indexed). While a phase runs, entries move
// from pending to processing to parsed/passed/failed/skipped.
type uploadJobSnapshot struct {
	JobID        string             `json:"job_id"`
	ProjectID    string             `json:"project_id,omitempty"`
	Filename     string             `json:"filename"`
	Kind         string             `json:"kind,omitempty"`
	OriginalPath string             `json:"original_path,omitempty"`
	Phase        string             `json:"phase"`  // parse | chunk
	Status       string             `json:"status"` // pending | running | parsed | completed | failed
	Entries      []rag.IngestEntry  `json:"entries"`
	Results      []rag.IngestResult `json:"results,omitempty"`
	Errors       []rag.IngestIssue  `json:"errors,omitempty"`
	ParseErrors  []rag.IngestIssue  `json:"parse_errors,omitempty"`
	ChunkErrors  []rag.IngestIssue  `json:"chunk_errors,omitempty"`
	Skipped      []rag.IngestIssue  `json:"skipped,omitempty"`
	Error        string             `json:"error,omitempty"`
	DurationMS   int64              `json:"duration_ms,omitempty"`
	CreatedAt    int64              `json:"created_at,omitempty"`
	UpdatedAt    int64              `json:"updated_at,omitempty"`
}

type uploadJob struct {
	id           string
	projectID    string
	filename     string
	kind         string
	originalPath string
	phase        string
	status       string
	entries      []rag.IngestEntry
	parsed       []rag.ParsedDocument
	parseErrors  []rag.IngestIssue
	parseSkipped []rag.IngestIssue
	results      []rag.IngestResult
	errors       []rag.IngestIssue
	chunkErrors  []rag.IngestIssue
	skipped      []rag.IngestIssue
	errMsg       string
	strategy     string
	processOpts  string
	chunkSize    int
	chunkOverlap int
	chunkOptions map[string]any
	docCancels   map[string]context.CancelFunc
	started      time.Time
	finished     time.Time
	createdAt    int64
	updatedAt    int64
}

type uploadJobStore struct {
	mu     sync.Mutex
	engine *rag.Engine
	jobs   map[string]*uploadJob
	order  []string
	seq    uint64
}

func newUploadJobStore(engine *rag.Engine) *uploadJobStore {
	return &uploadJobStore{engine: engine, jobs: make(map[string]*uploadJob)}
}

const maxRetainedUploadJobs = 100

func (s *uploadJobStore) create(filename, projectID string, entries []rag.IngestEntry) uploadJobSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seq++
	now := time.Now()
	id := "upload_" + now.Format("20060102150405") + "_" + itoa(s.seq)
	kind := "file"
	if strings.EqualFold(path.Ext(filename), ".zip") {
		kind = "zip"
	}
	for i := range entries {
		if entries[i].ID == "" {
			entries[i].ID = rag.EntryIDForFile(entries[i].File)
		}
		if entries[i].Kind == "" {
			entries[i].Kind = "file"
		}
	}
	originalPath := ""
	if s.engine != nil {
		originalPath = s.engine.PreserveOriginalPath(projectID, filename)
	}
	job := &uploadJob{
		id:           id,
		projectID:    projectID,
		filename:     filename,
		kind:         kind,
		originalPath: originalPath,
		phase:        "parse",
		status:       "pending",
		entries:      append([]rag.IngestEntry(nil), entries...),
		started:      now,
		createdAt:    now.Unix(),
		updatedAt:    now.Unix(),
	}
	s.jobs[id] = job
	s.order = append(s.order, id)
	s.persistLocked(job, "uploaded", "")
	s.pruneLocked()
	return s.snapshotLocked(job)
}

func (s *uploadJobStore) persistLocked(job *uploadJob, stage, message string, entryID ...string) {
	if s.engine == nil || job == nil {
		return
	}
	ctx := context.Background()
	now := time.Now()
	job.updatedAt = now.Unix()
	batch := &rag.IngestBatch{
		ID:             job.id,
		ProjectID:      job.projectID,
		Name:           job.filename,
		Filename:       job.filename,
		Kind:           job.kind,
		OriginalPath:   job.originalPath,
		Phase:          job.phase,
		Status:         persistedBatchStatus(job),
		Error:          job.errMsg,
		Strategy:       job.strategy,
		ProcessOptions: job.processOpts,
		ChunkTokenSize: job.chunkSize,
		ChunkOverlap:   job.chunkOverlap,
		ChunkOptions:   job.chunkOptions,
		CreatedAt:      job.createdAt,
		UpdatedAt:      now.Unix(),
		TotalEntries:   len(job.entries),
	}
	if batch.Status == rag.IngestStatusPending && job.status == "running" {
		if job.phase == "chunk" {
			batch.Status = rag.IngestStatusChunking
		} else {
			batch.Status = rag.IngestStatusParsing
		}
	}
	if job.createdAt == 0 {
		batch.CreatedAt = now.Unix()
	}
	if !job.started.IsZero() {
		batch.StartedAt = job.started.Unix()
	}
	if !job.finished.IsZero() {
		batch.FinishedAt = job.finished.Unix()
		batch.DurationMS = job.finished.Sub(job.started).Milliseconds()
	}
	rag.RecountIngestBatch(batch, job.entries)
	if err := s.engine.CreateIngestBatch(ctx, batch); err != nil {
		// CreateIngestBatch only fails on validation/serialization; try save for
		// an existing row before logging.
		if err2 := s.engine.SaveIngestBatch(ctx, batch); err2 != nil {
			slog.Warn("persist ingest batch failed", "job_id", job.id, "error", err2)
		}
	}
	if err := s.engine.SaveIngestEntries(ctx, job.projectID, job.id, job.entries); err != nil {
		slog.Warn("persist ingest entries failed", "job_id", job.id, "error", err)
	}
	if stage != "" {
		ev := rag.IngestEvent{
			BatchID: job.id,
			Stage:   stage,
			Status:  batch.Status,
			Message: message,
		}
		if len(entryID) > 0 {
			ev.EntryID = entryID[0]
		}
		_ = s.engine.AppendIngestEvent(ctx, job.projectID, ev)
	}
}

func persistedBatchStatus(job *uploadJob) string {
	if job == nil {
		return rag.IngestStatusPending
	}
	failed := 0
	passed := 0
	for _, en := range job.entries {
		switch en.Status {
		case rag.IngestEntryFailed:
			failed++
		case rag.IngestEntryPassed:
			passed++
		}
	}
	switch job.status {
	case "pending":
		return rag.IngestStatusPending
	case "running":
		if job.phase == "chunk" {
			return rag.IngestStatusChunking
		}
		return rag.IngestStatusParsing
	case "parsed":
		if failed > 0 {
			return rag.IngestStatusParsedWithErrors
		}
		return rag.IngestStatusParsed
	case "completed":
		if failed > 0 {
			return rag.IngestStatusCompletedWithError
		}
		return rag.IngestStatusCompleted
	case "failed":
		return rag.IngestStatusFailed
	default:
		if passed > 0 {
			return rag.IngestStatusCompleted
		}
		return rag.IngestStatusPending
	}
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
		s.persistLocked(job, "parse_started", "")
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
	if upd.Status == rag.IngestEntryFailed && upd.FailedPhase == "" {
		if job.phase == rag.IngestPhaseChunk {
			upd.FailedPhase = rag.IngestPhaseChunk
		} else {
			upd.FailedPhase = rag.IngestPhaseParse
		}
	}
	idx := entryIndex(job.entries, upd, true)
	if idx < 0 {
		if upd.ID == "" {
			upd.ID = rag.EntryIDForFile(upd.File)
		}
		job.entries = append(job.entries, upd)
	} else {
		job.entries[idx] = mergeEntry(job.entries[idx], upd)
	}
	stage := ""
	switch upd.Status {
	case rag.IngestEntryParsed:
		stage = "entry_parsed"
	case rag.IngestEntryFailed:
		stage = "entry_failed"
	case rag.IngestEntrySkipped:
		stage = "entry_skipped"
	}
	msg := upd.Error
	if msg == "" {
		msg = upd.Message
	}
	if stage != "" {
		s.persistLocked(job, stage, msg, upd.ID)
	} else {
		s.persistLocked(job, "", "")
	}
}

func mergeEntry(cur, upd rag.IngestEntry) rag.IngestEntry {
	if upd.ID != "" {
		cur.ID = upd.ID
	}
	if cur.ID == "" {
		cur.ID = rag.EntryIDForFile(cur.File)
	}
	if upd.ParentID != "" {
		cur.ParentID = upd.ParentID
	}
	if upd.File != "" {
		cur.File = upd.File
	}
	if upd.Name != "" {
		cur.Name = upd.Name
	}
	if upd.RelativePath != "" {
		cur.RelativePath = upd.RelativePath
	}
	if upd.Kind != "" {
		cur.Kind = upd.Kind
	}
	if upd.Depth != 0 {
		cur.Depth = upd.Depth
	}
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
	if upd.SizeBytes != 0 {
		cur.SizeBytes = upd.SizeBytes
	}
	if upd.StoragePath != "" {
		cur.StoragePath = upd.StoragePath
	}
	if upd.ExtractedPath != "" {
		cur.ExtractedPath = upd.ExtractedPath
	}
	if upd.ReplacementPath != "" {
		cur.ReplacementPath = upd.ReplacementPath
	}
	if upd.FailedPhase != "" {
		cur.FailedPhase = upd.FailedPhase
	}
	if upd.Paused {
		cur.Paused = true
	}
	if upd.Metadata != nil {
		cur.Metadata = upd.Metadata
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
		cur.FailedPhase = ""
		cur.Paused = false
	}
	if upd.Status == rag.IngestEntryParsed {
		cur.Error = ""
		cur.FailedPhase = ""
	}
	if upd.Status == rag.IngestEntryFailed || upd.Status == rag.IngestEntrySkipped {
		cur.Paused = false
	}
	return cur
}

// entryIndex picks the entry a status update belongs to. For updates that
// usually happen while an entry is pending/processing, prefer those states so
// duplicate names in an archive do not overwrite an already-final entry.
func entryIndex(entries []rag.IngestEntry, upd rag.IngestEntry, preferOpen bool) int {
	var prefer []string
	switch upd.Status {
	case rag.IngestEntrySkipped, rag.IngestEntryProcessing:
		prefer = []string{rag.IngestEntryPending, rag.IngestEntryProcessing, rag.IngestEntryParsed}
	case rag.IngestEntryParsed:
		prefer = []string{rag.IngestEntryProcessing, rag.IngestEntryPending}
	case rag.IngestEntryFailed, rag.IngestEntryPassed:
		prefer = []string{rag.IngestEntryProcessing, rag.IngestEntryPending, rag.IngestEntryParsed}
	default:
		prefer = []string{rag.IngestEntryPending, rag.IngestEntryProcessing, rag.IngestEntryParsed}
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

func (s *uploadJobStore) finishParse(id string, batch *rag.ParseBatchResult, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	job := s.jobs[id]
	if job == nil {
		return
	}
	job.phase = rag.IngestPhaseParse
	job.finished = time.Now()
	job.chunkErrors = nil
	if batch != nil {
		job.parsed = append([]rag.ParsedDocument(nil), batch.Documents...)
		job.parseErrors = append([]rag.IngestIssue(nil), batch.Errors...)
		job.parseSkipped = append([]rag.IngestIssue(nil), batch.Skipped...)
		job.errors = append([]rag.IngestIssue(nil), batch.Errors...)
		job.skipped = append([]rag.IngestIssue(nil), batch.Skipped...)
		for _, doc := range batch.Documents {
			s.applyFinalEntryLocked(job, rag.IngestEntry{
				File: doc.File, Status: rag.IngestEntryParsed, Parser: doc.Parser, DocID: doc.DocID,
				Message: "parsed; ready to chunk",
			})
		}
		for _, issue := range batch.Errors {
			s.applyFinalEntryLocked(job, rag.IngestEntry{
				File: issue.File, Status: rag.IngestEntryFailed, Error: issue.Message,
				FailedPhase: rag.IngestPhaseParse,
			})
		}
		for _, issue := range batch.Skipped {
			s.applyFinalEntryLocked(job, rag.IngestEntry{
				File: issue.File, Status: rag.IngestEntrySkipped, Message: issue.Message,
			})
		}
	}
	if err != nil {
		job.status = "failed"
		job.errMsg = err.Error()
		for i := range job.entries {
			if job.entries[i].Status == rag.IngestEntryPending || job.entries[i].Status == rag.IngestEntryProcessing {
				job.entries[i].Status = rag.IngestEntryFailed
				job.entries[i].Error = err.Error()
				job.entries[i].FailedPhase = rag.IngestPhaseParse
			}
		}
		s.persistLocked(job, "parse_failed", err.Error())
		s.pruneLocked()
		return
	}
	if len(job.parsed) == 0 {
		job.status = "failed"
		if job.errMsg == "" {
			job.errMsg = "no documents were parsed"
		}
		for i := range job.entries {
			if job.entries[i].Status == rag.IngestEntryPending || job.entries[i].Status == rag.IngestEntryProcessing {
				job.entries[i].Status = rag.IngestEntryFailed
				job.entries[i].Error = job.errMsg
				job.entries[i].FailedPhase = rag.IngestPhaseParse
			}
		}
		s.persistLocked(job, "parse_failed", job.errMsg)
		s.pruneLocked()
		return
	}
	job.status = "parsed"
	job.errMsg = ""
	for i := range job.entries {
		if job.entries[i].Status == rag.IngestEntryPending || job.entries[i].Status == rag.IngestEntryProcessing {
			job.entries[i].Status = rag.IngestEntryFailed
			job.entries[i].Error = "entry was not processed"
			job.entries[i].FailedPhase = rag.IngestPhaseParse
		}
	}
	s.persistLocked(job, "parse_complete", "")
	s.pruneLocked()
}

// beginChunk atomically moves a parsed job into the chunking phase. It returns
// the parsed documents to index and an HTTP status code when the job cannot be
// chunked.
func (s *uploadJobStore) beginChunk(id string, opts rag.IngestOptions) ([]rag.ParsedDocument, int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	job := s.jobs[id]
	if job == nil {
		return nil, http.StatusNotFound, fmt.Errorf("upload job not found")
	}
	if job.status == "pending" || job.status == "running" {
		return nil, http.StatusConflict, fmt.Errorf("upload job is still processing its previous step")
	}
	if len(job.parsed) == 0 {
		return nil, http.StatusBadRequest, fmt.Errorf("upload job has no parsed documents to chunk")
	}
	// Only entries that successfully completed parsing are eligible for
	// chunking. Failed/skipped/passed entries are left untouched so a failed
	// file is never chunked again.
	docsByFile := make(map[string]rag.ParsedDocument, len(job.parsed))
	for _, doc := range job.parsed {
		docsByFile[doc.File] = doc
	}
	docs := make([]rag.ParsedDocument, 0, len(job.parsed))
	pendingIndexes := make([]int, 0, len(job.parsed))
	for i := range job.entries {
		if job.entries[i].Status != rag.IngestEntryParsed || job.entries[i].Paused {
			continue
		}
		doc, ok := docsByFile[job.entries[i].File]
		if !ok || strings.TrimSpace(doc.DocID) == "" || strings.TrimSpace(doc.BlocksPath) == "" {
			continue
		}
		pendingIndexes = append(pendingIndexes, i)
		docs = append(docs, doc)
	}
	if len(docs) == 0 {
		return nil, http.StatusBadRequest, fmt.Errorf("upload job has no unpaused parsed documents to chunk")
	}
	job.phase = rag.IngestPhaseChunk
	job.status = "running"
	job.errMsg = ""
	job.strategy = opts.Strategy
	job.processOpts = opts.ProcessOptions
	job.chunkOverlap = 0
	if opts.ChunkOverlap != nil {
		job.chunkOverlap = *opts.ChunkOverlap
	}
	job.chunkSize = 0
	if opts.ChunkTokenSize != nil {
		job.chunkSize = *opts.ChunkTokenSize
	}
	job.chunkOptions = opts.ChunkOptions
	job.results = nil
	job.chunkErrors = nil
	job.docCancels = nil
	job.errors = append([]rag.IngestIssue(nil), job.parseErrors...)
	job.skipped = append([]rag.IngestIssue(nil), job.parseSkipped...)
	job.started = time.Now()
	job.finished = time.Time{}
	for _, i := range pendingIndexes {
		job.entries[i].Status = rag.IngestEntryPending
		job.entries[i].Chunks = 0
		job.entries[i].Tokens = 0
		job.entries[i].Error = ""
		job.entries[i].Message = ""
		job.entries[i].FailedPhase = ""
	}
	s.persistLocked(job, "chunk_started", "")
	return append([]rag.ParsedDocument(nil), docs...), http.StatusAccepted, nil
}

func (s *uploadJobStore) finishChunk(id string, batch *rag.IngestBatchResult, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	job := s.jobs[id]
	if job == nil {
		return
	}
	job.phase = rag.IngestPhaseChunk
	job.finished = time.Now()
	job.results = nil
	job.chunkErrors = nil
	job.errors = append([]rag.IngestIssue(nil), job.parseErrors...)
	job.skipped = append([]rag.IngestIssue(nil), job.parseSkipped...)
	if batch != nil {
		job.results = append([]rag.IngestResult(nil), batch.Results...)
		job.chunkErrors = append([]rag.IngestIssue(nil), batch.Errors...)
		job.errors = append(job.errors, batch.Errors...)
		job.skipped = append(job.skipped, batch.Skipped...)
		for _, res := range batch.Results {
			s.applyFinalEntryLocked(job, rag.IngestEntry{
				File: res.FilePath, Status: rag.IngestEntryPassed, Parser: res.ParseEngine,
				DocID: res.DocID, Chunks: res.Chunks, Tokens: res.Tokens,
			})
		}
		for _, issue := range batch.Errors {
			phase := issue.Phase
			if phase == "" {
				phase = rag.IngestPhaseChunk
			}
			s.applyFinalEntryLocked(job, rag.IngestEntry{
				File: issue.File, Status: rag.IngestEntryFailed, Error: issue.Message,
				FailedPhase: phase,
			})
		}
		for _, issue := range batch.Skipped {
			s.applyFinalEntryLocked(job, rag.IngestEntry{
				File: issue.File, Status: rag.IngestEntrySkipped, Message: issue.Message,
			})
		}
		for _, issue := range batch.Paused {
			s.applyFinalEntryLocked(job, rag.IngestEntry{
				File: issue.File, Status: rag.IngestEntryParsed, Paused: true, Message: "paused; ready to chunk",
			})
		}
	}
	job.docCancels = nil
	if err != nil {
		job.status = "failed"
		job.errMsg = err.Error()
		for i := range job.entries {
			if job.entries[i].Status == rag.IngestEntryPending || job.entries[i].Status == rag.IngestEntryProcessing {
				job.entries[i].Status = rag.IngestEntryFailed
				job.entries[i].Error = err.Error()
				job.entries[i].FailedPhase = rag.IngestPhaseChunk
			}
		}
		s.retainParsedDocsLocked(job)
		s.persistLocked(job, "chunk_failed", err.Error())
		s.pruneLocked()
		return
	}
	if batch != nil && len(batch.Paused) > 0 && err == nil {
		// Some entries were paused (or cancelled while processing). Keep the job
		// resumable and leave passed/failed/paused entries in their final states.
		job.status = "parsed"
		job.errMsg = ""
		for i := range job.entries {
			if job.entries[i].Status == rag.IngestEntryPending || job.entries[i].Status == rag.IngestEntryProcessing {
				job.entries[i].Status = rag.IngestEntryParsed
			}
		}
		s.retainParsedDocsLocked(job)
		s.persistLocked(job, "chunk_paused", "chunking paused; resume remaining entries")
		s.pruneLocked()
		return
	}
	job.status = "completed"
	job.errMsg = ""
	for i := range job.entries {
		if job.entries[i].Status == rag.IngestEntryPending || job.entries[i].Status == rag.IngestEntryProcessing {
			job.entries[i].Status = rag.IngestEntryFailed
			job.entries[i].Error = "entry was not processed"
			job.entries[i].FailedPhase = rag.IngestPhaseChunk
		}
	}
	s.retainParsedDocsLocked(job)
	s.persistLocked(job, "chunk_complete", "")
	s.pruneLocked()
}

// retainParsedDocsLocked drops chunked/failed documents from the in-memory
// scheduling list so later chunk requests only consider still-parsed entries.
func (s *uploadJobStore) retainParsedDocsLocked(job *uploadJob) {
	if job == nil || len(job.parsed) == 0 {
		return
	}
	stillParsed := make(map[string]bool)
	for _, en := range job.entries {
		if en.Status == rag.IngestEntryParsed {
			stillParsed[en.File] = true
		}
	}
	kept := job.parsed[:0]
	for _, doc := range job.parsed {
		if stillParsed[doc.File] {
			kept = append(kept, doc)
		}
	}
	job.parsed = kept
}

func (s *uploadJobStore) applyFinalEntryLocked(job *uploadJob, upd rag.IngestEntry) {
	idx := -1
	// Prefer an open entry with this file name.
	for _, status := range []string{rag.IngestEntryProcessing, rag.IngestEntryPending, rag.IngestEntryParsed} {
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
				if upd.Status == rag.IngestEntryFailed && upd.FailedPhase != "" &&
					job.entries[i].FailedPhase != "" && job.entries[i].FailedPhase != upd.FailedPhase {
					continue
				}
				idx = i
				break
			}
		}
		if idx < 0 && upd.Status != rag.IngestEntryFailed {
			for i := range job.entries {
				if job.entries[i].File == upd.File {
					idx = i
					break
				}
			}
		}
	}
	if idx < 0 {
		if upd.ID == "" {
			upd.ID = rag.EntryIDForFile(upd.File)
		}
		job.entries = append(job.entries, upd)
		return
	}
	job.entries[idx] = mergeEntry(job.entries[idx], upd)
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
		JobID:        job.id,
		ProjectID:    job.projectID,
		Filename:     job.filename,
		Kind:         job.kind,
		OriginalPath: job.originalPath,
		Phase:        job.phase,
		Status:       job.status,
		Entries:      append([]rag.IngestEntry(nil), job.entries...),
		Results:      append([]rag.IngestResult(nil), job.results...),
		Errors:       append([]rag.IngestIssue(nil), job.errors...),
		ParseErrors:  append([]rag.IngestIssue(nil), job.parseErrors...),
		ChunkErrors:  append([]rag.IngestIssue(nil), job.chunkErrors...),
		Skipped:      append([]rag.IngestIssue(nil), job.skipped...),
		Error:        job.errMsg,
		CreatedAt:    job.createdAt,
		UpdatedAt:    job.updatedAt,
	}
	if !job.finished.IsZero() {
		snap.DurationMS = job.finished.Sub(job.started).Milliseconds()
	}
	return snap
}

// legacyJobStatus maps persisted batch statuses to the legacy upload job
// statuses expected by existing endpoints/tests.
func legacyJobStatus(status string) string {
	switch status {
	case rag.IngestStatusPending:
		return "pending"
	case rag.IngestStatusParsing, rag.IngestStatusChunking:
		return "running"
	case rag.IngestStatusParsed, rag.IngestStatusParsedWithErrors:
		return "parsed"
	case rag.IngestStatusCompleted, rag.IngestStatusCompletedWithError:
		return "completed"
	case rag.IngestStatusFailed:
		return "failed"
	default:
		return "parsed"
	}
}

func snapshotFromDetail(detail *rag.IngestDetail) uploadJobSnapshot {
	if detail == nil {
		return uploadJobSnapshot{}
	}
	snap := uploadJobSnapshot{
		JobID:        detail.ID,
		ProjectID:    detail.ProjectID,
		Filename:     detail.Name,
		Kind:         detail.Kind,
		OriginalPath: detail.OriginalPath,
		Phase:        detail.Phase,
		Status:       legacyJobStatus(detail.Status),
		Entries:      append([]rag.IngestEntry(nil), detail.Entries...),
		Error:        detail.Error,
		CreatedAt:    detail.CreatedAt,
		UpdatedAt:    detail.UpdatedAt,
		DurationMS:   detail.DurationMS,
	}
	for _, en := range detail.Entries {
		switch en.Status {
		case rag.IngestEntryFailed:
			phase := en.FailedPhase
			if phase == "" {
				phase = rag.IngestPhaseParse
			}
			issue := rag.IngestIssue{File: en.File, Message: en.Error, Phase: phase}
			snap.Errors = append(snap.Errors, issue)
			if phase == rag.IngestPhaseChunk {
				snap.ChunkErrors = append(snap.ChunkErrors, issue)
			} else {
				snap.ParseErrors = append(snap.ParseErrors, issue)
			}
		case rag.IngestEntrySkipped:
			snap.Skipped = append(snap.Skipped, rag.IngestIssue{File: en.File, Message: en.Message})
		case rag.IngestEntryPassed:
			snap.Results = append(snap.Results, rag.IngestResult{
				ProjectID:     detail.ProjectID,
				DocID:         en.DocID,
				FilePath:      en.File,
				Chunks:        en.Chunks,
				Tokens:        en.Tokens,
				ParseEngine:   en.Parser,
				ExtractedPath: en.ExtractedPath,
			})
		}
	}
	return snap
}

// adopt loads a persisted batch into the in-memory job cache so a chunk or
// replacement requested after a server restart can continue working.
func (s *uploadJobStore) adopt(detail *rag.IngestDetail) uploadJobSnapshot {
	if detail == nil {
		return uploadJobSnapshot{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if existing := s.jobs[detail.ID]; existing != nil {
		return s.snapshotLocked(existing)
	}
	now := time.Now()
	started := now
	if detail.CreatedAt > 0 {
		started = time.Unix(detail.CreatedAt, 0)
	}
	job := &uploadJob{
		id:           detail.ID,
		projectID:    detail.ProjectID,
		filename:     detail.Name,
		kind:         detail.Kind,
		originalPath: detail.OriginalPath,
		phase:        detail.Phase,
		status:       legacyJobStatus(detail.Status),
		entries:      append([]rag.IngestEntry(nil), detail.Entries...),
		started:      started,
		createdAt:    detail.CreatedAt,
		updatedAt:    detail.UpdatedAt,
		strategy:     detail.Strategy,
		processOpts:  detail.ProcessOptions,
		chunkSize:    detail.ChunkTokenSize,
		chunkOverlap: detail.ChunkOverlap,
		chunkOptions: detail.ChunkOptions,
	}
	if detail.Status == rag.IngestStatusCompleted || detail.Status == rag.IngestStatusCompletedWithError {
		job.finished = now
	}
	recovered := false
	recoveryMessage := ""
	if detail.Status == rag.IngestStatusChunking || (detail.Status == rag.IngestStatusParsing && detail.Phase == rag.IngestPhaseChunk) {
		// A persisted chunking phase with no in-memory job means the server was
		// restarted or crashed mid-chunk. Keep completed/failed entries and put
		// interrupted entries back into the parsed state ready for chunking.
		for i := range job.entries {
			en := &job.entries[i]
			if en.Status == rag.IngestEntryPending || en.Status == rag.IngestEntryProcessing {
				en.Status = rag.IngestEntryParsed
				en.Chunks = 0
				en.Tokens = 0
				en.Error = ""
				en.FailedPhase = ""
				en.Message = "ready to chunk after server restart"
			}
		}
		job.phase = rag.IngestPhaseChunk
		job.status = "parsed"
		job.errMsg = ""
		recovered = true
		recoveryMessage = "chunking interrupted; remaining parsed entries are ready to retry"
	} else if detail.Status == rag.IngestStatusParsing {
		for i := range job.entries {
			en := &job.entries[i]
			if en.Status == rag.IngestEntryPending || en.Status == rag.IngestEntryProcessing {
				en.Status = rag.IngestEntryFailed
				en.Error = "server restarted during parsing"
				en.FailedPhase = rag.IngestPhaseParse
			}
		}
		job.phase = rag.IngestPhaseParse
		job.status = "failed"
		job.errMsg = "server restarted during parsing"
		recovered = true
		recoveryMessage = job.errMsg
	}
	for _, en := range job.entries {
		switch en.Status {
		case rag.IngestEntryFailed:
			phase := en.FailedPhase
			if phase == "" {
				phase = rag.IngestPhaseParse
			}
			issue := rag.IngestIssue{File: en.File, Message: en.Error, Phase: phase}
			if phase == rag.IngestPhaseChunk {
				job.chunkErrors = append(job.chunkErrors, issue)
			} else {
				job.parseErrors = append(job.parseErrors, issue)
			}
		case rag.IngestEntrySkipped:
			job.parseSkipped = append(job.parseSkipped, rag.IngestIssue{File: en.File, Message: en.Message})
		case rag.IngestEntryParsed:
			if en.DocID != "" && en.ExtractedPath != "" {
				job.parsed = append(job.parsed, rag.ParsedDocument{
					ProjectID:  detail.ProjectID,
					File:       en.File,
					DocID:      en.DocID,
					Parser:     en.Parser,
					BlocksPath: filepath.Join(en.ExtractedPath, "parsed", "blocks.jsonl"),
				})
			}
		}
	}
	job.errors = append(append([]rag.IngestIssue(nil), job.parseErrors...), job.chunkErrors...)
	job.skipped = append([]rag.IngestIssue(nil), job.parseSkipped...)
	s.jobs[job.id] = job
	s.order = append(s.order, job.id)
	if recovered {
		s.persistLocked(job, "recovered", recoveryMessage)
	}
	return s.snapshotLocked(job)
}

func (s *uploadJobStore) setDocCancel(id, file string, cancel context.CancelFunc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	job := s.jobs[id]
	if job == nil {
		return
	}
	if job.docCancels == nil {
		job.docCancels = map[string]context.CancelFunc{}
	}
	job.docCancels[file] = cancel
}

func (s *uploadJobStore) entryPaused(id, file string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	job := s.jobs[id]
	if job == nil {
		return false
	}
	for _, en := range job.entries {
		if en.File == file {
			return en.Paused
		}
	}
	return false
}

// setEntryPaused toggles the paused flag on one entry. Pausing an actively
// processing chunk cancels its context so it returns to parsed/paused.
func (s *uploadJobStore) setEntryPaused(id, entryID string, paused bool) (uploadJobSnapshot, int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	job := s.jobs[id]
	if job == nil {
		return uploadJobSnapshot{}, http.StatusNotFound, fmt.Errorf("upload job not found")
	}
	idx := -1
	for i := range job.entries {
		if job.entries[i].ID == entryID {
			idx = i
			break
		}
	}
	if idx < 0 {
		return uploadJobSnapshot{}, http.StatusNotFound, fmt.Errorf("ingest entry not found")
	}
	en := &job.entries[idx]
	if paused {
		switch en.Status {
		case rag.IngestEntryParsed, rag.IngestEntryPending, rag.IngestEntryProcessing:
		default:
			return uploadJobSnapshot{}, http.StatusConflict, fmt.Errorf("entry cannot be paused in status %s", en.Status)
		}
		en.Paused = true
		en.Message = "paused; ready to chunk"
		if en.Status == rag.IngestEntryPending {
			en.Status = rag.IngestEntryParsed
			en.Chunks = 0
			en.Tokens = 0
			en.Error = ""
			en.FailedPhase = ""
		}
		if en.Status == rag.IngestEntryProcessing {
			en.Error = ""
			en.FailedPhase = ""
			if cancel := job.docCancels[en.File]; cancel != nil {
				cancel()
			}
		}
	} else {
		if en.Status == rag.IngestEntryFailed || en.Status == rag.IngestEntryPassed || en.Status == rag.IngestEntrySkipped {
			return uploadJobSnapshot{}, http.StatusConflict, fmt.Errorf("entry cannot be resumed in status %s", en.Status)
		}
		en.Paused = false
		if en.Status == rag.IngestEntryPending || en.Status == rag.IngestEntryProcessing {
			en.Status = rag.IngestEntryParsed
		}
		en.Message = "ready to chunk"
		delete(job.docCancels, en.File)
	}
	stage := "entry_paused"
	message := "paused; ready to chunk"
	if !paused {
		stage = "entry_resumed"
		message = "ready to chunk"
	}
	s.persistLocked(job, stage, message, entryID)
	return s.snapshotLocked(job), http.StatusOK, nil
}

func (s *uploadJobStore) remove(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.jobs, id)
	for i, existing := range s.order {
		if existing == id {
			s.order = append(s.order[:i], s.order[i+1:]...)
			break
		}
	}
}

// refreshFromDetail updates the in-memory cache after an external persistent
// update (for example a surgical replacement performed by the engine).
func (s *uploadJobStore) refreshFromDetail(detail *rag.IngestDetail) {
	if detail == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	job := s.jobs[detail.ID]
	if job == nil {
		return
	}
	job.entries = append([]rag.IngestEntry(nil), detail.Entries...)
	job.phase = detail.Phase
	job.status = legacyJobStatus(detail.Status)
	job.errMsg = detail.Error
	job.updatedAt = detail.UpdatedAt
	job.parsed = job.parsed[:0]
	job.parseErrors = nil
	job.chunkErrors = nil
	job.parseSkipped = nil
	for _, en := range detail.Entries {
		switch en.Status {
		case rag.IngestEntryFailed:
			phase := en.FailedPhase
			if phase == "" {
				phase = rag.IngestPhaseParse
			}
			issue := rag.IngestIssue{File: en.File, Message: en.Error, Phase: phase}
			if phase == rag.IngestPhaseChunk {
				job.chunkErrors = append(job.chunkErrors, issue)
			} else {
				job.parseErrors = append(job.parseErrors, issue)
			}
		case rag.IngestEntrySkipped:
			job.parseSkipped = append(job.parseSkipped, rag.IngestIssue{File: en.File, Message: en.Message})
		case rag.IngestEntryParsed:
			if en.DocID != "" && en.ExtractedPath != "" {
				job.parsed = append(job.parsed, rag.ParsedDocument{
					ProjectID:  detail.ProjectID,
					File:       en.File,
					DocID:      en.DocID,
					Parser:     en.Parser,
					BlocksPath: filepath.Join(en.ExtractedPath, "parsed", "blocks.jsonl"),
				})
			}
		}
	}
	job.errors = append(append([]rag.IngestIssue(nil), job.parseErrors...), job.chunkErrors...)
	job.skipped = append([]rag.IngestIssue(nil), job.parseSkipped...)
}

func newIngestBatchID(prefix string) string {
	now := time.Now()
	return prefix + "_" + now.Format("20060102150405") + "_" + itoa(uint64(now.UnixNano()%1_000_000))
}

func traceEntryFromLabel(label, displayName, origPath, status, parser, docID string, chunks, tokens int, errMsg, extracted string) rag.IngestEntry {
	rel := label
	if strings.HasPrefix(label, displayName+"!") {
		rel = strings.TrimPrefix(label, displayName+"!")
	}
	leaf := rel
	if idx := strings.LastIndex(leaf, "!"); idx >= 0 {
		leaf = leaf[idx+1:]
	}
	leaf = path.Base(strings.ReplaceAll(leaf, "\\", "/"))
	storage := origPath
	if strings.Contains(label, "!") {
		storage = origPath + "!" + rel
	}
	return rag.IngestEntry{
		ID:            rag.EntryIDForFile(label),
		File:          label,
		Name:          leaf,
		RelativePath:  rel,
		Kind:          "file",
		Depth:         strings.Count(label, "!"),
		Status:        status,
		Parser:        parser,
		DocID:         docID,
		Chunks:        chunks,
		Tokens:        tokens,
		Error:         errMsg,
		StoragePath:   storage,
		ExtractedPath: extracted,
	}
}

// persistSyncIngest records a synchronous upload/text ingest in the trace
// store so every ingest is visible in the ingest history and detail canvas.
func persistSyncIngest(engine *rag.Engine, projectID, displayName, kind string, res *rag.IngestBatchResult, opts rag.IngestOptions, dur time.Duration) string {
	if engine == nil {
		return ""
	}
	ctx := context.Background()
	normProject := rag.NormalizeProjectID(projectID)
	batchID := newIngestBatchID("ing")
	now := time.Now()
	origPath := ""
	if kind != "text" {
		origPath = engine.PreserveOriginalPath(normProject, displayName)
	}
	entries := make([]rag.IngestEntry, 0, len(res.Results)+len(res.Errors)+len(res.Skipped))
	for _, item := range res.Results {
		en := traceEntryFromLabel(item.FilePath, displayName, origPath, rag.IngestEntryPassed, item.ParseEngine, item.DocID, item.Chunks, item.Tokens, "", item.ExtractedPath)
		if strings.HasPrefix(item.FilePath, displayName+"!") {
			en.Kind = "file"
		}
		entries = append(entries, en)
	}
	for _, issue := range res.Errors {
		en := traceEntryFromLabel(issue.File, displayName, origPath, rag.IngestEntryFailed, "", "", 0, 0, issue.Message, "")
		en.FailedPhase = issue.Phase
		if en.FailedPhase == "" {
			en.FailedPhase = rag.IngestPhaseParse
		}
		entries = append(entries, en)
	}
	for _, issue := range res.Skipped {
		en := traceEntryFromLabel(issue.File, displayName, origPath, rag.IngestEntrySkipped, "", "", 0, 0, "", "")
		en.Message = issue.Message
		entries = append(entries, en)
	}
	status := rag.IngestStatusCompleted
	if len(res.Results) == 0 {
		status = rag.IngestStatusFailed
	} else if len(res.Errors) > 0 {
		status = rag.IngestStatusCompletedWithError
	}
	batch := &rag.IngestBatch{
		ID:             batchID,
		ProjectID:      normProject,
		Name:           displayName,
		Filename:       displayName,
		Kind:           kind,
		OriginalPath:   origPath,
		Phase:          "chunk",
		Status:         status,
		Strategy:       opts.Strategy,
		ProcessOptions: opts.ProcessOptions,
		ChunkOptions:   opts.ChunkOptions,
		CreatedAt:      now.Unix(),
		UpdatedAt:      now.Unix(),
		StartedAt:      now.Unix(),
		FinishedAt:     now.Unix(),
		DurationMS:     dur.Milliseconds(),
	}
	if opts.ChunkTokenSize != nil {
		batch.ChunkTokenSize = *opts.ChunkTokenSize
	}
	if opts.ChunkOverlap != nil {
		batch.ChunkOverlap = *opts.ChunkOverlap
	}
	rag.RecountIngestBatch(batch, entries)
	if err := engine.CreateIngestBatch(ctx, batch); err != nil {
		slog.Warn("persist sync ingest batch failed", "batch_id", batchID, "error", err)
		return batchID
	}
	if err := engine.SaveIngestEntries(ctx, normProject, batchID, entries); err != nil {
		slog.Warn("persist sync ingest entries failed", "batch_id", batchID, "error", err)
	}
	_ = engine.AppendIngestEvent(ctx, normProject, rag.IngestEvent{
		BatchID: batchID, Stage: "uploaded", Status: status,
	})
	_ = engine.AppendIngestEvent(ctx, normProject, rag.IngestEvent{
		BatchID: batchID, Stage: "chunk_complete", Status: status,
		Message: res.IngestID,
	})
	res.IngestID = batchID
	return batchID
}

// planUploadEntries lists top-level archive entries so the UI can render
// pending nodes before processing starts. Nested archives are expanded live.
func planUploadEntries(srcPath, displayName string) []rag.IngestEntry {
	rootEntry := rag.IngestEntry{
		ID:           rag.EntryIDForFile(displayName),
		File:         displayName,
		Name:         displayName,
		RelativePath: displayName,
		Kind:         "file",
		Status:       rag.IngestEntryPending,
	}
	zr, err := zip.OpenReader(srcPath)
	if err != nil {
		return []rag.IngestEntry{rootEntry}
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
		file := displayName + "!" + clean
		entries = append(entries, rag.IngestEntry{
			ID:           rag.EntryIDForFile(file),
			File:         file,
			Name:         path.Base(clean),
			RelativePath: clean,
			Kind:         "file",
			Depth:        1,
			Status:       rag.IngestEntryPending,
		})
	}
	if !sawFile {
		return []rag.IngestEntry{rootEntry}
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

// runParseFileSafely contains panics inside a background parse job so a
// failed upload is reported to the UI instead of terminating the API server.
func runParseFileSafely(engine *rag.Engine, tmpPath, displayName string, opts rag.IngestOptions) (batch *rag.ParseBatchResult, err error) {
	defer func() {
		if r := recover(); r != nil {
			slog.Error("upload parse job panic",
				"filename", displayName,
				"panic", fmt.Sprint(r),
				"stack", string(debug.Stack()),
			)
			batch = nil
			err = fmt.Errorf("internal panic while parsing %s: %v", displayName, r)
		}
	}()
	return engine.ParseFile(context.Background(), tmpPath, displayName, opts)
}

// runChunkParsedSafely contains panics inside a background chunking job. The
// engine already isolates per-document panics; this is a last-resort guard.
func runChunkParsedSafely(engine *rag.Engine, docs []rag.ParsedDocument, opts rag.IngestOptions) (batch *rag.IngestBatchResult, err error) {
	defer func() {
		if r := recover(); r != nil {
			slog.Error("upload chunk job panic",
				"documents", len(docs),
				"panic", fmt.Sprint(r),
				"stack", string(debug.Stack()),
			)
			batch = nil
			err = fmt.Errorf("internal panic while chunking parsed documents: %v", r)
		}
	}()
	return engine.ChunkParsedDocuments(context.Background(), docs, opts)
}

func startUploadJob(store *uploadJobStore, engine *rag.Engine, tmpPath, displayName string, opts rag.IngestOptions) uploadJobSnapshot {
	entries := planUploadEntries(tmpPath, displayName)
	snap := store.create(displayName, opts.ProjectID, entries)
	jobID := snap.JobID
	opts.OnEntry = func(entry rag.IngestEntry) {
		store.updateEntry(jobID, entry)
	}
	go func() {
		defer os.RemoveAll(filepath.Dir(tmpPath))
		store.setRunning(jobID)
		start := time.Now()
		slog.Info("upload parse job started", "job_id", jobID, "filename", displayName, "entries", len(entries))
		batch, err := runParseFileSafely(engine, tmpPath, displayName, opts)
		store.finishParse(jobID, batch, err)
		if err != nil {
			slog.Error("upload parse job failed", "job_id", jobID, "filename", displayName, "duration_ms", time.Since(start).Milliseconds(), "error", err)
			return
		}
		slog.Info("upload parse job finished",
			"job_id", jobID,
			"filename", displayName,
			"documents", len(batch.Documents),
			"errors", len(batch.Errors),
			"skipped", len(batch.Skipped),
			"duration_ms", time.Since(start).Milliseconds(),
		)
	}()
	return snap
}

func startChunkJob(store *uploadJobStore, engine *rag.Engine, jobID string, docs []rag.ParsedDocument, opts rag.IngestOptions) {
	opts.OnEntry = func(entry rag.IngestEntry) {
		store.updateEntry(jobID, entry)
	}
	opts.ShouldPause = func(file string) bool {
		return store.entryPaused(jobID, file)
	}
	opts.OnDocStart = func(file string, cancel context.CancelFunc) {
		store.setDocCancel(jobID, file, cancel)
	}
	go func() {
		start := time.Now()
		slog.Info("upload chunk job started", "job_id", jobID, "documents", len(docs), "strategy", opts.Strategy)
		batch, err := runChunkParsedSafely(engine, docs, opts)
		store.finishChunk(jobID, batch, err)
		if err != nil {
			slog.Error("upload chunk job failed", "job_id", jobID, "duration_ms", time.Since(start).Milliseconds(), "error", err)
			return
		}
		results, errorsCount, pausedCount := 0, 0, 0
		if batch != nil {
			results = len(batch.Results)
			errorsCount = len(batch.Errors)
			pausedCount = len(batch.Paused)
		}
		slog.Info("upload chunk job finished",
			"job_id", jobID,
			"documents", results,
			"errors", errorsCount,
			"paused", pausedCount,
			"duration_ms", time.Since(start).Milliseconds(),
		)
	}()
}
