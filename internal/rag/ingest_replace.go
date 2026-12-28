package rag

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// ReplaceIngestEntry stores a replacement upload for a failed entry,
// re-parses (and chunks, if the batch already reached the chunking phase) only
// that entry into its existing mirrored output directory, and updates the
// batch/entry trace records.
func (e *Engine) ReplaceIngestEntry(ctx context.Context, batchID, entryID, filename string, r io.Reader, opts IngestOptions) (*IngestDetail, error) {
	projectID, err := e.requireProject(ctx, opts.ProjectID)
	if err != nil {
		return nil, err
	}
	detail, err := e.GetIngestBatch(ctx, batchID, projectID)
	if err != nil {
		return nil, err
	}
	entryIdx := -1
	for i := range detail.Entries {
		if detail.Entries[i].ID == entryID {
			entryIdx = i
			break
		}
	}
	if entryIdx < 0 {
		return nil, ErrNotFound
	}
	entry := detail.Entries[entryIdx]
	if entry.Status == IngestEntryPending || entry.Status == IngestEntryProcessing {
		return nil, fmt.Errorf("rag: entry is still %s; wait for it to finish before replacing", entry.Status)
	}
	if strings.TrimSpace(filename) == "" {
		filename = entry.Name
	}
	replacementPath, err := e.saveReplacementFile(ctx, projectID, batchID, entryID, filename, r)
	if err != nil {
		return nil, err
	}
	replacementName := filepath.Base(replacementPath)
	newFile := replaceLeafName(entry.File, replacementName)
	newRelative := replaceLeafName(entry.RelativePath, replacementName)

	projectOut := projectOutputDir(e.outputDir, projectID)
	stableDocID := entry.DocID
	if stableDocID == "" {
		stableDocID = "doc_" + sha256Hex(batchID + "|" + entryID)[:16]
	}
	relOut := replacementOutputRel(detail, entry, projectOut, stableDocID)
	targetDir := filepath.Join(projectOut, relOut)

	parseOpts := IngestOptions{
		ProjectID:      projectID,
		DocID:          stableDocID,
		Strategy:       firstNonEmpty(opts.Strategy, detail.Strategy),
		ProcessOptions: firstNonEmpty(opts.ProcessOptions, detail.ProcessOptions),
		ChunkOptions:   opts.ChunkOptions,
		SkipOriginal:   true,
		OutputRelPath:  relOut,
		SourceLabel:    newFile,
	}
	if parseOpts.ChunkOptions == nil {
		parseOpts.ChunkOptions = detail.ChunkOptions
	}
	if opts.ChunkTokenSize != nil {
		parseOpts.ChunkTokenSize = opts.ChunkTokenSize
	} else if detail.ChunkTokenSize > 0 {
		n := detail.ChunkTokenSize
		parseOpts.ChunkTokenSize = &n
	}
	if opts.ChunkOverlap != nil {
		parseOpts.ChunkOverlap = opts.ChunkOverlap
	} else if detail.ChunkOverlap > 0 {
		n := detail.ChunkOverlap
		parseOpts.ChunkOverlap = &n
	}

	_ = e.AppendIngestEvent(ctx, projectID, IngestEvent{
		BatchID: batchID,
		EntryID: entryID,
		Stage:   "replace_uploaded",
		Status:  IngestEntryProcessing,
		Message: replacementPath,
	})

	parsed, parseErr := e.ParseFile(ctx, replacementPath, newFile, parseOpts)
	if parseErr != nil || parsed == nil || len(parsed.Documents) == 0 {
		entry.Status = IngestEntryFailed
		entry.FailedPhase = IngestPhaseParse
		entry.StoragePath = replacementPath
		entry.ReplacementPath = replacementPath
		entry.ExtractedPath = targetDir
		if parseErr != nil {
			entry.Error = parseErr.Error()
		} else {
			entry.Error = "replacement produced no parsed document"
		}
		detail.Entries[entryIdx] = entry
		batch := detail.IngestBatch
		RecountIngestBatch(&batch, detail.Entries)
		batch.UpdatedAt = time.Now().Unix()
		_ = e.SaveIngestBatch(ctx, &batch)
		_ = e.SaveIngestEntry(ctx, projectID, batchID, entry)
		_ = e.AppendIngestEvent(ctx, projectID, IngestEvent{
			BatchID: batchID,
			EntryID: entryID,
			Stage:   "entry_failed",
			Status:  IngestEntryFailed,
			Message: entry.Error,
		})
		if parseErr == nil {
			parseErr = errors.New("rag: replacement produced no parsed document")
		}
		return e.GetIngestBatch(ctx, batchID, projectID)
	}
	doc := parsed.Documents[0]
	oldDocID := entry.DocID
	if oldDocID != "" {
		if derr := e.DeleteDocument(ctx, oldDocID, projectID); derr != nil && !errors.Is(derr, ErrNotFound) {
			return nil, fmt.Errorf("rag: remove old document: %w", derr)
		}
	}

	shouldChunk := detail.Phase == IngestPhaseChunk ||
		detail.Status == IngestStatusCompleted ||
		detail.Status == IngestStatusCompletedWithError ||
		detail.Status == IngestStatusChunking ||
		entry.Status == IngestEntryPassed ||
		(entry.Status == IngestEntryFailed && entry.FailedPhase == IngestPhaseChunk)

	entry.Name = replacementName
	entry.RelativePath = newRelative
	entry.File = newFile
	entry.Parser = doc.Parser
	entry.DocID = doc.DocID
	entry.ExtractedPath = targetDir
	entry.StoragePath = replacementPath
	entry.ReplacementPath = replacementPath
	entry.Error = ""
	entry.Message = ""
	entry.FailedPhase = ""

	if shouldChunk {
		chunkBatch, chunkErr := e.ChunkParsedDocuments(ctx, parsed.Documents, parseOpts)
		if chunkErr != nil || chunkBatch == nil || len(chunkBatch.Results) == 0 {
			entry.Status = IngestEntryFailed
			entry.FailedPhase = IngestPhaseChunk
			if chunkErr != nil {
				entry.Error = chunkErr.Error()
			} else {
				entry.Error = "replacement chunking produced no result"
			}
			detail.Entries[entryIdx] = entry
			batch := detail.IngestBatch
			RecountIngestBatch(&batch, detail.Entries)
			batch.UpdatedAt = time.Now().Unix()
			_ = e.SaveIngestBatch(ctx, &batch)
			_ = e.SaveIngestEntry(ctx, projectID, batchID, entry)
			_ = e.AppendIngestEvent(ctx, projectID, IngestEvent{
				BatchID: batchID,
				EntryID: entryID,
				Stage:   "entry_failed",
				Status:  IngestEntryFailed,
				Message: entry.Error,
			})
			return e.GetIngestBatch(ctx, batchID, projectID)
		}
		item := chunkBatch.Results[0]
		entry.Status = IngestEntryPassed
		entry.DocID = item.DocID
		entry.Parser = firstNonEmpty(item.ParseEngine, entry.Parser)
		entry.Chunks = item.Chunks
		entry.Tokens = item.Tokens
		entry.Message = "replaced and re-indexed"
	} else {
		entry.Status = IngestEntryParsed
		entry.Chunks = 0
		entry.Tokens = 0
		entry.Message = "replaced; ready to chunk"
	}
	detail.Entries[entryIdx] = entry

	batch := detail.IngestBatch
	batch.Strategy = parseOpts.Strategy
	batch.ProcessOptions = parseOpts.ProcessOptions
	if parseOpts.ChunkTokenSize != nil {
		batch.ChunkTokenSize = *parseOpts.ChunkTokenSize
	}
	if parseOpts.ChunkOverlap != nil {
		batch.ChunkOverlap = *parseOpts.ChunkOverlap
	}
	batch.ChunkOptions = parseOpts.ChunkOptions
	batch.UpdatedAt = time.Now().Unix()
	if shouldChunk {
		batch.Phase = IngestPhaseChunk
	}
	RecountIngestBatch(&batch, detail.Entries)
	if batch.FailedEntries > 0 {
		if shouldChunk {
			batch.Status = IngestStatusCompletedWithError
		} else {
			batch.Status = IngestStatusParsedWithErrors
		}
	} else {
		if shouldChunk {
			batch.Status = IngestStatusCompleted
		} else {
			batch.Status = IngestStatusParsed
		}
	}
	batch.Error = ""
	if batch.FinishedAt == 0 {
		batch.FinishedAt = time.Now().Unix()
	}
	if err := e.SaveIngestBatch(ctx, &batch); err != nil {
		return nil, err
	}
	if err := e.SaveIngestEntry(ctx, projectID, batchID, entry); err != nil {
		return nil, err
	}
	_ = e.AppendIngestEvent(ctx, projectID, IngestEvent{
		BatchID: batchID,
		EntryID: entryID,
		Stage:   "replaced",
		Status:  entry.Status,
		Message: replacementPath,
	})
	return e.GetIngestBatch(ctx, batchID, projectID)
}

func (e *Engine) saveReplacementFile(ctx context.Context, projectID, batchID, entryID, filename string, r io.Reader) (string, error) {
	name := sanitizeFilename(filename)
	if strings.TrimSpace(name) == "" || name == "." || name == ".." {
		name = "replacement.bin"
	}
	dir := filepath.Join(e.originalDir, projectID, "replacements", batchID, entryID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	dst := filepath.Join(dir, name)
	tmp, err := os.CreateTemp(dir, ".replacement-*")
	if err != nil {
		return "", err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := io.Copy(tmp, r); err != nil {
		tmp.Close()
		return "", err
	}
	if err := tmp.Chmod(0o644); err != nil {
		tmp.Close()
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	if err := os.Rename(tmpPath, dst); err != nil {
		return "", err
	}
	cleanup = false
	return dst, nil
}

func replacementOutputRel(detail *IngestDetail, entry IngestEntry, projectOut, stableDocID string) string {
	if strings.TrimSpace(entry.ExtractedPath) != "" {
		if rel, err := filepath.Rel(projectOut, entry.ExtractedPath); err == nil {
			rel = filepath.Clean(rel)
			if rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel) {
				return rel
			}
		}
	}
	if detail != nil && strings.EqualFold(filepath.Ext(detail.Name), ".zip") && strings.TrimSpace(entry.RelativePath) != "" {
		root := strings.TrimSuffix(detail.Name, filepath.Ext(detail.Name))
		rel := strings.ReplaceAll(entry.RelativePath, "!", "/")
		return filepath.Join(sanitizeFilename(root), filepath.FromSlash(rel))
	}
	return stableDocID
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func replaceLeafName(p, newName string) string {
	if strings.TrimSpace(p) == "" {
		return newName
	}
	idx := strings.LastIndexAny(p, "!/\\")
	if idx < 0 {
		return newName
	}
	return p[:idx+1] + newName
}
