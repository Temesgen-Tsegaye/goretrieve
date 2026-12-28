package rag

import (
	"context"
	"encoding/json"
	"fmt"
	"path"
	"sort"
	"strings"
	"time"

	"goretrieve/internal/chunking"
)

const (
	nsIngestBatches = "ingest_batches"
	nsIngestEntries = "ingest_entries"
	nsIngestEvents  = "ingest_events"
)

// Ingest batch statuses.
const (
	IngestStatusPending            = "pending"
	IngestStatusParsing            = "parsing"
	IngestStatusParsed             = "parsed"
	IngestStatusParsedWithErrors   = "parsed_with_errors"
	IngestStatusChunking           = "chunking"
	IngestStatusCompleted          = "completed"
	IngestStatusCompletedWithError = "completed_with_errors"
	IngestStatusFailed             = "failed"
)

// IngestBatch is the persisted trace record for one ingest operation.
type IngestBatch struct {
	ID                 string         `json:"id"`
	ProjectID          string         `json:"project_id,omitempty"`
	Name               string         `json:"name"`
	Filename           string         `json:"filename,omitempty"`
	Kind               string         `json:"kind"` // file | zip | text
	OriginalPath       string         `json:"original_path,omitempty"`
	ContentHash        string         `json:"content_hash,omitempty"`
	SizeBytes          int64          `json:"size_bytes,omitempty"`
	Phase              string         `json:"phase"`  // parse | chunk
	Status             string         `json:"status"` // pending|parsing|parsed|parsed_with_errors|chunking|completed|completed_with_errors|failed
	Error              string         `json:"error,omitempty"`
	Strategy           string         `json:"strategy,omitempty"`
	ProcessOptions     string         `json:"process_options,omitempty"`
	ChunkTokenSize     int            `json:"chunk_token_size,omitempty"`
	ChunkOverlap       int            `json:"chunk_overlap_token_size,omitempty"`
	ChunkOptions       map[string]any `json:"chunk_options,omitempty"`
	TotalEntries       int            `json:"total_entries"`
	ParsedEntries      int            `json:"parsed_entries"`
	ChunkedEntries     int            `json:"chunked_entries"`
	FailedEntries      int            `json:"failed_entries"`
	ParseFailedEntries int            `json:"parse_failed_entries"`
	ChunkFailedEntries int            `json:"chunk_failed_entries"`
	PausedEntries      int            `json:"paused_entries"`
	SkippedEntries     int            `json:"skipped_entries"`
	CreatedAt          int64          `json:"created_at"`
	UpdatedAt          int64          `json:"updated_at"`
	StartedAt          int64          `json:"started_at,omitempty"`
	FinishedAt         int64          `json:"finished_at,omitempty"`
	DurationMS         int64          `json:"duration_ms,omitempty"`
	OriginalFilename   string         `json:"original_filename,omitempty"`
}

// IngestEvent is an append-only trace event inside one ingest batch.
type IngestEvent struct {
	ID        string `json:"id"`
	BatchID   string `json:"batch_id"`
	EntryID   string `json:"entry_id,omitempty"`
	Stage     string `json:"stage"`
	Status    string `json:"status,omitempty"`
	Message   string `json:"message,omitempty"`
	CreatedAt int64  `json:"created_at"`
}

// IngestDetail is the detail-page view of a batch: batch metadata plus its
// entries (including nested archive paths) and trace events.
type IngestDetail struct {
	IngestBatch
	Entries []IngestEntry `json:"entries"`
	Events  []IngestEvent `json:"events,omitempty"`
}

// EntryIDForFile returns a stable entry id derived from the display path.
func EntryIDForFile(file string) string {
	return "ent_" + sha256Hex(file)[:12]
}

func makeTraceEntry(label, displayName, storageRoot, extracted, parser, status, docID, message string) IngestEntry {
	rel := label
	if strings.HasPrefix(label, displayName+"!") {
		rel = strings.TrimPrefix(label, displayName+"!")
	}
	leaf := rel
	if idx := strings.LastIndex(leaf, "!"); idx >= 0 {
		leaf = leaf[idx+1:]
	}
	leaf = path.Base(strings.ReplaceAll(leaf, "\\", "/"))
	storage := storageRoot
	if strings.Contains(label, "!") {
		storage = storageRoot + "!" + rel
	}
	kind := "file"
	if strings.EqualFold(path.Ext(leaf), ".zip") {
		kind = "zip"
	}
	return IngestEntry{
		ID:            EntryIDForFile(label),
		File:          label,
		Name:          leaf,
		RelativePath:  rel,
		Kind:          kind,
		Depth:         strings.Count(label, "!"),
		Status:        status,
		Parser:        parser,
		DocID:         docID,
		Message:       message,
		StoragePath:   storage,
		ExtractedPath: extracted,
	}
}

func (e *Engine) ingestKV(projectID string) chunking.KVStore {
	return projectKVFor(e.kv, projectID)
}

func encodeRecord(v any) ([]byte, error) {
	return json.Marshal(v)
}

// CreateIngestBatch persists a new ingest batch record.
func (e *Engine) CreateIngestBatch(ctx context.Context, batch *IngestBatch) error {
	if batch == nil || strings.TrimSpace(batch.ID) == "" {
		return fmt.Errorf("rag: ingest batch id is required")
	}
	projectID, err := e.requireProject(ctx, batch.ProjectID)
	if err != nil {
		return err
	}
	batch.ProjectID = projectID
	if batch.CreatedAt == 0 {
		batch.CreatedAt = time.Now().Unix()
	}
	if batch.UpdatedAt == 0 {
		batch.UpdatedAt = batch.CreatedAt
	}
	if batch.Kind == "" {
		batch.Kind = "file"
	}
	if batch.Phase == "" {
		batch.Phase = IngestPhaseParse
	}
	if batch.Status == "" {
		batch.Status = IngestStatusPending
	}
	raw, err := encodeRecord(batch)
	if err != nil {
		return err
	}
	kv := e.ingestKV(projectID)
	if err := kv.Upsert(ctx, nsIngestBatches, map[string][]byte{batch.ID: raw}); err != nil {
		return err
	}
	return kv.Flush(ctx, nsIngestBatches)
}

// SaveIngestBatch updates an existing ingest batch record.
func (e *Engine) SaveIngestBatch(ctx context.Context, batch *IngestBatch) error {
	if batch == nil || strings.TrimSpace(batch.ID) == "" {
		return fmt.Errorf("rag: ingest batch id is required")
	}
	batch.UpdatedAt = time.Now().Unix()
	raw, err := encodeRecord(batch)
	if err != nil {
		return err
	}
	kv := e.ingestKV(batch.ProjectID)
	if err := kv.Upsert(ctx, nsIngestBatches, map[string][]byte{batch.ID: raw}); err != nil {
		return err
	}
	return kv.Flush(ctx, nsIngestBatches)
}

// SaveIngestEntries upserts the given entries for a batch.
func (e *Engine) SaveIngestEntries(ctx context.Context, projectID, batchID string, entries []IngestEntry) error {
	if len(entries) == 0 {
		return nil
	}
	projectID, err := e.requireProject(ctx, projectID)
	if err != nil {
		return err
	}
	items := make(map[string][]byte, len(entries))
	for i := range entries {
		en := entries[i]
		if en.ID == "" {
			en.ID = EntryIDForFile(en.File)
		}
		en.UpdatedAt = time.Now().Unix()
		if en.CreatedAt == 0 {
			en.CreatedAt = en.UpdatedAt
		}
		raw, err := encodeRecord(en)
		if err != nil {
			return err
		}
		items[batchID+"/"+en.ID] = raw
		entries[i] = en
	}
	kv := e.ingestKV(projectID)
	if err := kv.Upsert(ctx, nsIngestEntries, items); err != nil {
		return err
	}
	return kv.Flush(ctx, nsIngestEntries)
}

// SaveIngestEntry upserts one entry.
func (e *Engine) SaveIngestEntry(ctx context.Context, projectID, batchID string, entry IngestEntry) error {
	return e.SaveIngestEntries(ctx, projectID, batchID, []IngestEntry{entry})
}

// ListIngestBatches lists all persisted ingest batches for a project, newest
// first.
func (e *Engine) ListIngestBatches(ctx context.Context, projectID string) ([]IngestBatch, error) {
	projectID, err := e.requireProject(ctx, projectID)
	if err != nil {
		return nil, err
	}
	items, err := e.ingestKV(projectID).List(ctx, nsIngestBatches, "")
	if err != nil {
		return nil, err
	}
	out := make([]IngestBatch, 0, len(items))
	for _, raw := range items {
		var b IngestBatch
		if err := json.Unmarshal(raw, &b); err != nil {
			continue
		}
		if b.ProjectID == "" {
			b.ProjectID = projectID
		}
		out = append(out, b)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].CreatedAt != out[j].CreatedAt {
			return out[i].CreatedAt > out[j].CreatedAt
		}
		return out[i].ID > out[j].ID
	})
	return out, nil
}

// ListIngestEntries returns all entries of a batch.
func (e *Engine) ListIngestEntries(ctx context.Context, projectID, batchID string) ([]IngestEntry, error) {
	projectID, err := e.requireProject(ctx, projectID)
	if err != nil {
		return nil, err
	}
	items, err := e.ingestKV(projectID).List(ctx, nsIngestEntries, batchID+"/")
	if err != nil {
		return nil, err
	}
	out := make([]IngestEntry, 0, len(items))
	for _, raw := range items {
		var en IngestEntry
		if err := json.Unmarshal(raw, &en); err != nil {
			continue
		}
		out = append(out, en)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].File != out[j].File {
			return out[i].File < out[j].File
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

// ListIngestEvents returns the trace events for a batch in chronological order.
func (e *Engine) ListIngestEvents(ctx context.Context, projectID, batchID string) ([]IngestEvent, error) {
	projectID, err := e.requireProject(ctx, projectID)
	if err != nil {
		return nil, err
	}
	items, err := e.ingestKV(projectID).List(ctx, nsIngestEvents, batchID+"/")
	if err != nil {
		return nil, err
	}
	out := make([]IngestEvent, 0, len(items))
	for _, raw := range items {
		var ev IngestEvent
		if err := json.Unmarshal(raw, &ev); err != nil {
			continue
		}
		out = append(out, ev)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].CreatedAt != out[j].CreatedAt {
			return out[i].CreatedAt < out[j].CreatedAt
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

// AppendIngestEvent appends a trace event to a batch.
func (e *Engine) AppendIngestEvent(ctx context.Context, projectID string, ev IngestEvent) error {
	projectID, err := e.requireProject(ctx, projectID)
	if err != nil {
		return err
	}
	if strings.TrimSpace(ev.BatchID) == "" {
		return fmt.Errorf("rag: ingest event batch id is required")
	}
	now := time.Now()
	if ev.CreatedAt == 0 {
		ev.CreatedAt = now.Unix()
	}
	if ev.ID == "" {
		ev.ID = fmt.Sprintf("evt_%d", now.UnixNano())
	}
	raw, err := encodeRecord(ev)
	if err != nil {
		return err
	}
	kv := e.ingestKV(projectID)
	if err := kv.Upsert(ctx, nsIngestEvents, map[string][]byte{ev.BatchID + "/" + ev.ID: raw}); err != nil {
		return err
	}
	return kv.Flush(ctx, nsIngestEvents)
}

// GetIngestBatch returns a batch with its entries and trace events.
func (e *Engine) GetIngestBatch(ctx context.Context, batchID, projectID string) (*IngestDetail, error) {
	projectID, err := e.requireProject(ctx, projectID)
	if err != nil {
		return nil, err
	}
	raw, ok, err := e.ingestKV(projectID).Get(ctx, nsIngestBatches, batchID)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrNotFound
	}
	var batch IngestBatch
	if err := json.Unmarshal(raw, &batch); err != nil {
		return nil, fmt.Errorf("rag: decode ingest batch %q: %w", batchID, err)
	}
	if batch.ProjectID == "" {
		batch.ProjectID = projectID
	}
	entries, err := e.ListIngestEntries(ctx, projectID, batchID)
	if err != nil {
		return nil, err
	}
	events, err := e.ListIngestEvents(ctx, projectID, batchID)
	if err != nil {
		return nil, err
	}
	return &IngestDetail{IngestBatch: batch, Entries: entries, Events: events}, nil
}

// RecountIngestBatch updates batch counters from its entries. Parse/ingest
// failures and chunk failures are counted separately while FailedEntries keeps
// the combined total.
func RecountIngestBatch(batch *IngestBatch, entries []IngestEntry) {
	if batch == nil {
		return
	}
	batch.TotalEntries = len(entries)
	batch.ParsedEntries = 0
	batch.ChunkedEntries = 0
	batch.FailedEntries = 0
	batch.ParseFailedEntries = 0
	batch.ChunkFailedEntries = 0
	batch.PausedEntries = 0
	batch.SkippedEntries = 0
	for _, en := range entries {
		if en.Paused {
			batch.PausedEntries++
		}
		switch en.Status {
		case IngestEntryParsed:
			batch.ParsedEntries++
		case IngestEntryPassed:
			batch.ParsedEntries++
			batch.ChunkedEntries++
		case IngestEntryFailed:
			batch.FailedEntries++
			if en.FailedPhase == IngestPhaseChunk {
				// The file parsed successfully even though chunking failed.
				batch.ParsedEntries++
				batch.ChunkFailedEntries++
			} else {
				batch.ParseFailedEntries++
			}
		case IngestEntrySkipped:
			batch.SkippedEntries++
		}
	}
}

// IngestBatchHasParsed reports whether a batch has at least one entry ready to
// chunk or already chunked.
func IngestBatchHasParsed(entries []IngestEntry) bool {
	for _, en := range entries {
		if en.Status == IngestEntryParsed || en.Status == IngestEntryPassed {
			return true
		}
	}
	return false
}
