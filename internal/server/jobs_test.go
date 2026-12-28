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
