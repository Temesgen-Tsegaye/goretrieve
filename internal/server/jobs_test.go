package server

import (
	"errors"
	"net/http"
	"testing"

	"goretrieve/internal/rag"
)

func TestBeginChunkSkipsFailedEntriesAndDoesNotRetryChunkFailures(t *testing.T) {
	store := newUploadJobStore(nil)
	job := &uploadJob{
		id:     "job_1",
		phase:  rag.IngestPhaseParse,
		status: "parsed",
		entries: []rag.IngestEntry{
			{ID: "ent_ok", File: "bundle.zip!good.txt", Status: rag.IngestEntryParsed, DocID: "doc_ok"},
			{ID: "ent_parse", File: "bundle.zip!bad.docx", Status: rag.IngestEntryFailed, FailedPhase: rag.IngestPhaseParse, Error: "invalid docx"},
		},
		parsed: []rag.ParsedDocument{
			{File: "bundle.zip!good.txt", DocID: "doc_ok", BlocksPath: "/tmp/good/parsed/blocks.jsonl"},
		},
	}
	store.jobs[job.id] = job
	store.order = append(store.order, job.id)

	docs, status, err := store.beginChunk(job.id, rag.IngestOptions{Strategy: "R"})
	if err != nil || status != http.StatusAccepted {
		t.Fatalf("beginChunk status=%d err=%v", status, err)
	}
	if len(docs) != 1 || docs[0].File != "bundle.zip!good.txt" {
		t.Fatalf("chunk docs = %+v, want only good.txt", docs)
	}
	if job.entries[0].Status != rag.IngestEntryPending {
		t.Fatalf("scheduled entry = %+v, want pending", job.entries[0])
	}
	if job.entries[1].Status != rag.IngestEntryFailed || job.entries[1].FailedPhase != rag.IngestPhaseParse {
		t.Fatalf("parse-failed entry changed during chunk start: %+v", job.entries[1])
	}

	// Simulate the scheduled file failing during chunking.
	store.finishChunk(job.id, &rag.IngestBatchResult{
		Errors: []rag.IngestIssue{{
			File:    "bundle.zip!good.txt",
			Message: "chunk exploded",
			Phase:   rag.IngestPhaseChunk,
		}},
	}, errors.New("chunk exploded"))

	if job.entries[0].Status != rag.IngestEntryFailed || job.entries[0].FailedPhase != rag.IngestPhaseChunk {
		t.Fatalf("chunk-failed entry = %+v, want failed_phase chunk", job.entries[0])
	}
	if job.entries[1].Status != rag.IngestEntryFailed || job.entries[1].FailedPhase != rag.IngestPhaseParse {
		t.Fatalf("parse-failed entry overwritten by chunk failure: %+v", job.entries[1])
	}
	if len(job.parseErrors) != 0 || len(job.chunkErrors) != 1 {
		t.Fatalf("phase errors: parse=%+v chunk=%+v", job.parseErrors, job.chunkErrors)
	}

	// A failed file is not chunked again on a retry request.
	if docs, status, err := store.beginChunk(job.id, rag.IngestOptions{Strategy: "R"}); err == nil || status != http.StatusBadRequest || len(docs) != 0 {
		t.Fatalf("retry beginChunk = docs %+v status %d err %v, want 400 and no docs", docs, status, err)
	}
}

func TestPauseResumeEntryScheduling(t *testing.T) {
	store := newUploadJobStore(nil)
	job := &uploadJob{
		id:     "job_pause",
		phase:  rag.IngestPhaseParse,
		status: "parsed",
		entries: []rag.IngestEntry{
			{ID: "ent_a", File: "bundle.zip!a.txt", Status: rag.IngestEntryParsed, DocID: "doc_a", ExtractedPath: "/tmp/a"},
			{ID: "ent_b", File: "bundle.zip!b.txt", Status: rag.IngestEntryParsed, DocID: "doc_b", ExtractedPath: "/tmp/b"},
		},
		parsed: []rag.ParsedDocument{
			{File: "bundle.zip!a.txt", DocID: "doc_a", BlocksPath: "/tmp/a/parsed/blocks.jsonl"},
			{File: "bundle.zip!b.txt", DocID: "doc_b", BlocksPath: "/tmp/b/parsed/blocks.jsonl"},
		},
	}
	store.jobs[job.id] = job
	store.order = append(store.order, job.id)

	snap, status, err := store.setEntryPaused(job.id, "ent_a", true)
	if err != nil || status != http.StatusOK {
		t.Fatalf("pause status=%d err=%v", status, err)
	}
	if !snap.Entries[0].Paused || snap.Entries[0].Message != "paused; ready to chunk" {
		t.Fatalf("paused entry = %+v", snap.Entries[0])
	}
	docs, status, err := store.beginChunk(job.id, rag.IngestOptions{Strategy: "R"})
	if err != nil || status != http.StatusAccepted || len(docs) != 1 || docs[0].File != "bundle.zip!b.txt" {
		t.Fatalf("beginChunk with paused = docs %+v status %d err %v", docs, status, err)
	}
	store.finishChunk(job.id, &rag.IngestBatchResult{
		Results: []rag.IngestResult{{DocID: "doc_b", FilePath: "bundle.zip!b.txt", Chunks: 1}},
		Paused:  []rag.IngestIssue{{File: "bundle.zip!a.txt", Message: "paused", Phase: rag.IngestPhaseChunk}},
	}, nil)
	if job.status != "parsed" {
		t.Fatalf("job status after paused chunk = %q, want parsed", job.status)
	}
	if !job.entries[0].Paused || job.entries[0].Status != rag.IngestEntryParsed {
		t.Fatalf("paused entry after chunk = %+v", job.entries[0])
	}
	if job.entries[1].Status != rag.IngestEntryPassed {
		t.Fatalf("processed entry = %+v, want passed", job.entries[1])
	}

	if snap, status, err = store.setEntryPaused(job.id, "ent_a", false); err != nil || status != http.StatusOK {
		t.Fatalf("resume status=%d err=%v", status, err)
	}
	if snap.Entries[0].Paused || snap.Status != "parsed" {
		t.Fatalf("resumed snapshot = %+v", snap)
	}
	docs, status, err = store.beginChunk(job.id, rag.IngestOptions{Strategy: "R"})
	if err != nil || status != http.StatusAccepted || len(docs) != 1 || docs[0].File != "bundle.zip!a.txt" {
		t.Fatalf("resume beginChunk = docs %+v status %d err %v", docs, status, err)
	}
}

func TestAdoptRecoversInterruptedChunking(t *testing.T) {
	store := newUploadJobStore(nil)
	detail := &rag.IngestDetail{
		IngestBatch: rag.IngestBatch{
			ID:        "job_interrupted",
			ProjectID: "default",
			Name:      "bundle.zip",
			Kind:      "zip",
			Phase:     "chunk",
			Status:    rag.IngestStatusChunking,
		},
		Entries: []rag.IngestEntry{
			{ID: "passed", File: "bundle.zip!done.txt", Status: rag.IngestEntryPassed, DocID: "doc_done", Chunks: 2},
			{ID: "pending", File: "bundle.zip!pending.txt", Status: rag.IngestEntryPending, DocID: "doc_pending", ExtractedPath: "/tmp/pending", Parser: "internal"},
			{ID: "processing", File: "bundle.zip!active.txt", Status: rag.IngestEntryProcessing, DocID: "doc_active", ExtractedPath: "/tmp/active", Parser: "internal"},
			{ID: "parse-failed", File: "bundle.zip!broken.docx", Status: rag.IngestEntryFailed, FailedPhase: rag.IngestPhaseParse, Error: "bad docx"},
			{ID: "skipped", File: "bundle.zip!dup.txt", Status: rag.IngestEntrySkipped, Message: "duplicate"},
		},
	}
	snap := store.adopt(detail)
	if snap.Status != "parsed" || snap.Phase != "chunk" || len(snap.Entries) != 5 {
		t.Fatalf("adopted snapshot = %+v", snap)
	}
	statusByID := map[string]rag.IngestEntry{}
	for _, en := range snap.Entries {
		statusByID[en.ID] = en
	}
	if statusByID["passed"].Status != rag.IngestEntryPassed {
		t.Fatalf("passed entry changed: %+v", statusByID["passed"])
	}
	if statusByID["parse-failed"].Status != rag.IngestEntryFailed || statusByID["parse-failed"].FailedPhase != rag.IngestPhaseParse {
		t.Fatalf("parse-failed entry changed: %+v", statusByID["parse-failed"])
	}
	if statusByID["skipped"].Status != rag.IngestEntrySkipped {
		t.Fatalf("skipped entry changed: %+v", statusByID["skipped"])
	}
	for _, id := range []string{"pending", "processing"} {
		if statusByID[id].Status != rag.IngestEntryParsed {
			t.Fatalf("interrupted entry %s = %+v, want parsed", id, statusByID[id])
		}
	}
	docs, status, err := store.beginChunk("job_interrupted", rag.IngestOptions{Strategy: "R"})
	if err != nil || status != http.StatusAccepted {
		t.Fatalf("resume beginChunk status=%d err=%v", status, err)
	}
	if len(docs) != 2 {
		t.Fatalf("resumed docs = %+v, want only pending and processing entries", docs)
	}
	for _, doc := range docs {
		if doc.File == "bundle.zip!done.txt" || doc.File == "bundle.zip!broken.docx" || doc.File == "bundle.zip!dup.txt" {
			t.Fatalf("resume scheduled non-pending doc %+v", doc)
		}
	}
}
