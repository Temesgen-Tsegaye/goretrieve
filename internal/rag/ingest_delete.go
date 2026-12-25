package rag

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// DeleteIngestBatch removes an entire ingest batch: all entry records, events,
// extracted outputs, replacement files, preserved original (when unused by
// other batches), and all associated documents/chunks/vectors.
func (e *Engine) DeleteIngestBatch(ctx context.Context, batchID, projectID string) error {
	projectID, err := e.requireProject(ctx, projectID)
	if err != nil {
		return err
	}
	detail, err := e.GetIngestBatch(ctx, batchID, projectID)
	if err != nil {
		return err
	}
	for _, entry := range detail.Entries {
		if entry.DocID != "" {
			_ = e.DeleteDocument(ctx, entry.DocID, projectID)
		}
		e.removeEntryFiles(projectID, entry)
	}
	e.removeOriginalIfUnused(ctx, projectID, detail.OriginalPath, batchID)

	kv := e.ingestKV(projectID)
	if items, lerr := kv.List(ctx, nsIngestEntries, batchID+"/"); lerr == nil && len(items) > 0 {
		keys := make([]string, 0, len(items))
		for k := range items {
			keys = append(keys, k)
		}
		_ = kv.Delete(ctx, nsIngestEntries, keys)
	}
	if items, lerr := kv.List(ctx, nsIngestEvents, batchID+"/"); lerr == nil && len(items) > 0 {
		keys := make([]string, 0, len(items))
		for k := range items {
			keys = append(keys, k)
		}
		_ = kv.Delete(ctx, nsIngestEvents, keys)
	}
	_ = kv.Delete(ctx, nsIngestBatches, []string{batchID})
	_ = kv.Flush(ctx, nsIngestBatches)
	_ = kv.Flush(ctx, nsIngestEntries)
	_ = kv.Flush(ctx, nsIngestEvents)
	return nil
}

// DeleteIngestEntry removes one entry from a batch. If it was the last entry,
// the whole batch is removed and batchDeleted is true.
func (e *Engine) DeleteIngestEntry(ctx context.Context, batchID, entryID, projectID string) (batchDeleted bool, detail *IngestDetail, err error) {
	projectID, err = e.requireProject(ctx, projectID)
	if err != nil {
		return false, nil, err
	}
	current, err := e.GetIngestBatch(ctx, batchID, projectID)
	if err != nil {
		return false, nil, err
	}
	idx := -1
	for i := range current.Entries {
		if current.Entries[i].ID == entryID {
			idx = i
			break
		}
	}
	if idx < 0 {
		return false, nil, ErrNotFound
	}
	entry := current.Entries[idx]
	if entry.DocID != "" {
		_ = e.DeleteDocument(ctx, entry.DocID, projectID)
	}
	e.removeEntryFiles(projectID, entry)

	kv := e.ingestKV(projectID)
	_ = kv.Delete(ctx, nsIngestEntries, []string{batchID + "/" + entryID})
	if items, lerr := kv.List(ctx, nsIngestEvents, batchID+"/"); lerr == nil {
		var keys []string
		for k, raw := range items {
			var ev IngestEvent
			if json.Unmarshal(raw, &ev) == nil && ev.EntryID == entryID {
				keys = append(keys, k)
			}
		}
		if len(keys) > 0 {
			_ = kv.Delete(ctx, nsIngestEvents, keys)
		}
	}
	_ = kv.Flush(ctx, nsIngestEntries)
	_ = kv.Flush(ctx, nsIngestEvents)

	remaining := make([]IngestEntry, 0, len(current.Entries)-1)
	remaining = append(remaining, current.Entries[:idx]...)
	remaining = append(remaining, current.Entries[idx+1:]...)
	if len(remaining) == 0 {
		e.removeOriginalIfUnused(ctx, projectID, current.OriginalPath, batchID)
		if items, lerr := kv.List(ctx, nsIngestEvents, batchID+"/"); lerr == nil && len(items) > 0 {
			keys := make([]string, 0, len(items))
			for k := range items {
				keys = append(keys, k)
			}
			_ = kv.Delete(ctx, nsIngestEvents, keys)
		}
		_ = kv.Delete(ctx, nsIngestBatches, []string{batchID})
		_ = kv.Flush(ctx, nsIngestBatches)
		_ = kv.Flush(ctx, nsIngestEvents)
		return true, nil, nil
	}

	batch := current.IngestBatch
	RecountIngestBatch(&batch, remaining)
	chunkPhase := batch.Phase == "chunk" ||
		batch.Status == IngestStatusCompleted ||
		batch.Status == IngestStatusCompletedWithError ||
		batch.Status == IngestStatusChunking
	if chunkPhase {
		batch.Phase = "chunk"
		if batch.FailedEntries > 0 {
			batch.Status = IngestStatusCompletedWithError
		} else {
			batch.Status = IngestStatusCompleted
		}
	} else {
		if batch.FailedEntries > 0 {
			batch.Status = IngestStatusParsedWithErrors
		} else {
			batch.Status = IngestStatusParsed
		}
	}
	batch.UpdatedAt = time.Now().Unix()
	if err := e.SaveIngestBatch(ctx, &batch); err != nil {
		return false, nil, err
	}
	_ = e.AppendIngestEvent(ctx, projectID, IngestEvent{
		BatchID: batchID,
		EntryID: entryID,
		Stage:   "entry_deleted",
		Status:  entry.Status,
	})
	updated, err := e.GetIngestBatch(ctx, batchID, projectID)
	return false, updated, err
}

func (e *Engine) removeEntryFiles(projectID string, entry IngestEntry) {
	projectOut := projectOutputDir(e.outputDir, projectID)
	if strings.TrimSpace(entry.ExtractedPath) != "" {
		_ = os.RemoveAll(entry.ExtractedPath)
		cleanupEmptyParents(entry.ExtractedPath, projectOut)
	}
	if strings.TrimSpace(entry.ReplacementPath) != "" {
		_ = os.Remove(entry.ReplacementPath)
		cleanupEmptyParents(entry.ReplacementPath, filepath.Join(e.originalDir, projectID))
	}
}

func (e *Engine) removeOriginalIfUnused(ctx context.Context, projectID, originalPath, excludeBatchID string) {
	originalPath = strings.TrimSpace(originalPath)
	if originalPath == "" {
		return
	}
	batches, err := e.ListIngestBatches(ctx, projectID)
	if err == nil {
		for _, b := range batches {
			if b.ID != excludeBatchID && strings.TrimSpace(b.OriginalPath) == originalPath {
				return
			}
		}
	}
	_ = os.Remove(originalPath)
	cleanupEmptyParents(originalPath, filepath.Join(e.originalDir, projectID))
}

func cleanupEmptyParents(path, stop string) {
	stop = filepath.Clean(stop)
	dir := filepath.Clean(filepath.Dir(path))
	for {
		if dir == stop || dir == "." || dir == string(filepath.Separator) {
			return
		}
		if !strings.HasPrefix(dir, stop+string(filepath.Separator)) {
			return
		}
		if err := os.Remove(dir); err != nil {
			return
		}
		dir = filepath.Dir(dir)
	}
}
