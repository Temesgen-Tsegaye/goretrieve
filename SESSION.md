# Session notes — LightRAG parity work

Date: 2026-12-16 (session with OpenCode)

## What was discussed

1. Compared goretrieve's parser/ingestion layer with LightRAG's extraction/post-extraction phases:
   - LightRAG pipeline: `PENDING → PARSING → ANALYZING → PROCESSING → PROCESSED | FAILED`.
   - `PARSING`: parser engine writes LightRAG sidecars (`*.blocks.jsonl`, `tables/drawings/equations.json`, assets).
   - `ANALYZING`: multimodal analysis (`i`/`t`/`e` options) writes `surrounding` and `llm_analyze_result` into sidecars.
   - `PROCESSING`: chunking (`F`/`R`/`V`/`P`/`C`) → multimodal chunks → embedding-limit split → sidecar refs → persist chunks/vectors → entity/relation LLM extraction → graph merge → flush → `PROCESSED`.
   - Retrieval flow: keyword extraction → vector search on chunks/entities/relations → graph expansion → KV text/provenance lookups → token-budget context → LLM answer.

2. Architecture decisions:
   - Storage behind common interfaces, with different database engines per category:
     - **KV**: PostgreSQL (preferred), MySQL, SQLite
     - **Vector**: pgvector (preferred), Qdrant, MySQL vector, SQLite `sqlite-vec`
     - **Graph**: Neo4j (preferred)
   - KV + vector can share the same instance/database for colocated profiles (Postgres+pgvector, MySQL+vector, SQLite+sqlite-vec).
   - Embedding: local OSS `Qwen3-Embedding-0.6B` (1024 dims, Apache 2.0) via Ollama or llama.cpp; free hosted option for testing: Cloudflare Workers AI `@cf/qwen/qwen3-embedding-0.6b` (same model/dims; free daily Neurons quota). Embedding must be behind an interface.
   - LLM/multimodal analysis: default DeepSeek API (OpenAI-compatible endpoint, `DEEPSEEK_API_KEY` env, different chat/vision model IDs per request), behind an interface so it can be swapped for local OpenAI-compatible Ollama/llama.cpp.
   - Local CPU OSS model candidates researched:
     - Text analysis/extraction: Qwen2.5 1.5B-Instruct / Qwen3 1.7B; lighter Llama 3.2 1B, Gemma 3 1B.
     - Vision: Moondream 2 (low-end CPU), SmolVLM2-256M/500M (ultra-light), Qwen2.5-VL-3B / Qwen3-VL-2B (better OCR/quality, slower on CPU).
   - Multimodal chunks (`i/t/e`) require `llm_analyze_result` from `ANALYZING` before chunking can emit them.

## What was implemented in this session

New package: `internal/chunking/`

- Shared interfaces (`store.go`): `KVStore`, `VectorStore`, `Embedder`, `Tokenizer`; namespace constants for `full_docs`, `doc_status`, `text_chunks`, `chunks_vdb`, and downstream KG/cache namespaces.
- Reference implementations (`memory.go`): concurrency-safe `MemoryKVStore`, `MemoryVectorStore`, `FakeEmbedder`, `RuneTokenizer` approximate tokenizer.
- Chunkers:
  - `fixed.go` (`F` fixed token windows/overlap, split by character)
  - `recursive.go` (`R` recursive character splitting using separator cascade)
  - `vector.go` (`V` semantic vector chunking; uses existing `uax29/v2/sentences` library for sentence splitting + Embedder + thresholds)
  - `paragraph.go` (`P` sidecar paragraph-semantic chunking, table splitting, references drop)
  - `custom.go` (`C` custom/legacy chunker callback, fixed-token fallback)
- Multimodal chunk builder (`multimodal.go`): reads enabled sidecar modalities, handles `llm_analyze_result` statuses, exact labels/format, truncation, deterministic chunk IDs and cache refs.
- Sidecar reader (`sidecar.go`): LightRAG-compatible blocks/modalities sidecars (supports `<base>.blocks.jsonl` and goretrieve `<doc>.parsed/blocks.jsonl` layouts), corrupt-sidecar errors, merged content reconstruction.
- Backfill (`backfill.go`): maps F/R/V/C-fallback chunks to sidecar block IDs; returns `ChunkBlockMatchError` on failure.
- Embedding limit split (`embedlimit.go`): hard-splits chunks at embedder token limit preserving heading/sidecar refs.
- Chunk keys (`keys.go`): explicit `chunk_id` → positional `doc-chunk-NNN` → hash keys with collision guard.
- Pipeline (`pipeline.go`): `ProcessDocument` / `ProcessStoredDocument`, resume purge, concurrent writes (`doc_status=PROCESSING`, `text_chunks`, `chunks_vdb`), store flush, `PROCESSED`/`FAILED` transitions and metadata.
- Options (`options.go`): LightRAG process options parser (`i/t/e/!`, `F/R/V/P/C`) and chunk option resolution.
- Types/errors (`types.go`): `Chunk`, `FullDoc`, `DocStatusRecord`, errors, defaults.

Adapters and providers:

- `internal/chunking/adapters/postgres`:
  - `KV` using `github.com/jackc/pgx/v5` (schema ensure, get/getmany/upsert/delete/list/flush/drop).
  - `VectorStore` using `github.com/pgvector/pgvector-go` (pgvector extension, JSONB metadata, GIN/HNSW indexes, cosine search, filters, batch upsert/delete).
  - Optional integration tests gated by `GORETRIEVE_TEST_POSTGRES_DSN`.
- `internal/chunking/adapters/httpembed`:
  - HTTP embedding clients for Ollama `/api/embed`, Ollama `/v1/embeddings`, and generic OpenAI-compatible `/v1/embeddings`; batching, API key, dimension checks, timeouts.
- Dependencies added: `jackc/pgx/v5 v5.11.0`, `pgvector-go v0.4.1`, `clipperhouse/uax29/v2 v2.7.0` (direct). Pinned cached transitive versions for offline resolution in `go.mod`.

## Existing Go libraries check

- Used `pgx`, `pgvector-go`, `uax29/v2/sentences`.
- `tiktoken-go` / `langchaingo` were **not available** in the module cache and Go proxy network access was unreachable in this environment, so `RuneTokenizer` remains the default approximate tokenizer. The `Tokenizer` interface allows swapping in a tiktoken-compatible implementation later.
- MySQL/SQLite/Qdrant/Neo4j client drivers were not cached/fetchable offline; adapters are still pending.

## Tests

Run:

```bash
go test ./...
go test -race ./internal/chunking/...
go vet ./internal/chunking/...
```

- All package tests pass, including chunkers, sidecar, multimodal, backfill, embedding-limit, pipeline, HTTP embedding providers.
- Postgres integration tests skip unless:

```bash
GORETRIEVE_TEST_POSTGRES_DSN=postgres://user:pass@localhost:5432/rag go test ./internal/chunking/adapters/postgres
```

## Next steps

1. Add remaining storage adapters behind existing interfaces:
   - SQLite KV + `sqlite-vec` vector adapter
   - MySQL KV + MySQL vector adapter
   - Qdrant vector adapter
   - Neo4j graph adapter
2. Add real tokenizer adapter (`tiktoken-go` or equivalent) when dependency can be fetched; wire model/encoding selection.
3. Implement LLM/Chat provider interface and OpenAI-compatible client (DeepSeek default; Ollama/llama.cpp local fallback) plus multimodal analyzer (`ANALYZING` stage) using the existing prompts/sidecar schema.
4. Implement entity/relation extraction and graph merge (`PROCESSING` stage) consuming `text_chunks`/LLM cache and writing `entities_vdb`/`relationships_vdb`/Neo4j.
5. Wire chunking pipeline into CLI/config (`rag.yaml` storage/embedding/processing config) and add integration tests for colocated Postgres+pgvector setup.
6. Optional later phase: retrieval/query modes (`local`/`global`/`hybrid`/`naive`/`mix`) and server/API layer.

## Useful reference paths in local LightRAG checkout

`/home/temesgen/work/my-projects/LightRAG`:
- `lightrag/pipeline.py` (`_parse_worker`, `_analyze_worker`, `process_single_document`, `_build_mm_chunks_from_sidecars`)
- `lightrag/sidecar/ir.py`, `writer.py`
- `docs/LightRAGSidecarFormat.md`
- `docs/FileProcessingPipeline.md`
- `lightrag/chunker/` (`token_size.py`, `recursive_character.py`, `paragraph_semantic.py`)
- `lightrag/operate.py` (`extract_entities`, `merge_nodes_and_edges`)
