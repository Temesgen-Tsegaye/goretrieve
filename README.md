# goretrieve

Memory-efficient document ingestion and retrieval for a Go RAG system. The
service parses files into streamed JSONL content blocks, chunks them with
provenance, embeds and stores them, and exposes hybrid keyword + vector
retrieval through a Gin HTTP API with a Next.js UI.

```
Next.js UI (web/)  ──/api proxy──▶  Gin API (internal/server)
                                      └─ rag.Engine (internal/rag)
                                           ├─ parser registry / ingest sidecars
                                           ├─ chunking pipeline (strategies, embeddings)
                                           ├─ KV + vector stores (memory or Postgres/pgvector)
                                           ├─ retriever (BM25 + vector + hybrid)
                                           └─ optional answer agent (Google ADK Go + DeepSeek/OpenAI-compatible)
```

## Full stack quick start

Prerequisites: Go 1.27+, Node.js 20.9+ (npm). No external service is required
for the default setup: it uses in-memory stores and a built-in lexical
(hashing) embedder.

```bash
# Optional: answer generation via a Google ADK agent (DeepSeek by default).
cp .env.example .env   # fill DEEPSEEK_API_KEY if you want generated answers

# Terminal 1 — Gin API on :8080
go run ./cmd/rag serve

# Terminal 2 — Next.js UI on :3000
cd web
npm install
npm run dev
```

Open <http://localhost:3000>. Next.js proxies `/api/*` to
`http://localhost:8080` (override with `BACKEND_URL` at build/start time). The
Next.js project in `web/` was scaffolded with `npx create-next-app@latest`
(App Router, TypeScript, Tailwind CSS).

What the UI does:

- **Ingest** — paste text or upload a file (text, Markdown, CSV, Office, PDF,
  images, ZIP archives, and other formats routed by the parser registry). ZIP
  uploads (including nested archives up to three levels) are expanded and each
  entry becomes its own document; the upload view renders a live status graph
  per entry (pending, processing, passed, failed, skipped). Choose a chunking
  strategy (`F`/`R`/`V`/`P`), token size/overlap, and multimodal analysis flags
  (`i`/`t`/`e`). Files are parsed to LightRAG-shaped sidecars under
  `data/extracted` (gitignored) and then chunked.
- **Library** — list documents and statuses, inspect ordered chunks with token
  counts, heading trails, sidecar references and chunk method, filter/expand
  content, and delete documents.
- **Retrieve** — search with `hybrid`, `keyword` (BM25) or `vector` mode, set
  top-K and optional document filter, inspect per-hit vector/keyword scores and
  the assembled token-budgeted prompt context. When an answer model is
  configured, toggle **Generate an answer** to synthesize a cited response from
  the retrieved chunks.

Useful commands:

```bash
make build        # build bin/rag
make serve        # run the Gin API
make web-dev      # run Next.js dev server
make web-build    # production Next.js build
make web-lint     # ESLint + TypeScript checks via Next
go test ./...     # Go test suite (chunking, retrieval, engine, HTTP API)
```

Production-ish run:

```bash
go build -o bin/rag ./cmd/rag
./bin/rag serve --addr :8080

cd web && npm run build && npm run start   # serves on :3000, proxies /api to :8080
```

If the UI is served from a different origin than the API (for example a static
export), set `NEXT_PUBLIC_API_BASE=http://localhost:8080` when building the
frontend and add that origin to `server.cors_origins` in `rag.yaml`.

## Configuration (`rag.yaml`)

The same `rag.yaml` configures both parser engines and the retrieval server.
Additional sections:

```yaml
server:
  addr: ":8080"
  cors_origins: [http://localhost:3000, http://127.0.0.1:3000]

storage:
  backend: memory            # memory (default) | postgres
  postgres_dsn_env: GORETRIEVE_POSTGRES_DSN
  kv_table: goretrieve_kv
  vector_table: goretrieve_chunks_vdb

embedding:
  provider: local            # local | ollama | openai | fake
  base_url: http://localhost:11434
  model: qwen3-embedding:0.6b
  batch_size: 64
  # dimension defaults: local=512, fake=64, ollama/openai=1024

chunking:
  default_strategy: R
  chunk_token_size: 1200
  chunk_overlap_token_size: 100
  embedding_token_limit: 0   # >0 hard-splits chunks before embedding
  embedding_batch_size: 64

retrieval:
  default_mode: hybrid       # hybrid | keyword | vector
  default_top_k: 8
  max_top_k: 50
  vector_weight: 0.6
  keyword_weight: 0.4
  token_budget: 4000

llm:
  # Google ADK answer agent over an OpenAI-compatible Chat Completions endpoint.
  enabled: true
  base_url: https://api.deepseek.com
  model: deepseek-chat
  api_key_env: DEEPSEEK_API_KEY

ingest:
  output_dir: data/extracted
```

Environment overrides: `GORETRIEVE_ADDR`, `GORETRIEVE_STORAGE`, `GORETRIEVE_LOG_LEVEL`
(see `.env.example`; `.env` is loaded automatically and is gitignored). CLI flags
`--config` and `--addr` override the file.

### Logs

`rag serve` writes structured text logs to stderr: startup configuration, every
HTTP request (method, path, status, latency, client IP and handler error), upload
details and per-entry archive parse/chunk results. Failed entries include the
file label and error message; processed entries include parser, chunk and token
counts. Use `GORETRIEVE_LOG_LEVEL=debug` for additional indexing detail:

```bash
GORETRIEVE_LOG_LEVEL=debug go run ./cmd/rag serve
# or redirect to a file:
go run ./cmd/rag serve 2> rag.log
```

### Chunking strategies

| Letter | Method recorded | Behaviour |
|---|---|---|
| `F` | `fixed_token` | Fixed-size token windows with overlap |
| `R` | `recursive_character` | Recursive split on paragraphs/lines/sentences (default) |
| `V` | `semantic_vector` | Sentence-boundary splitting scored by the embedder |
| `P` | `paragraph_semantic` | Sidecar-aware paragraph chunks preserving headings/blocks (falls back for plain text) |
| `C` | legacy/custom fallback | Custom/legacy chunking fallback path |

`process_options` accepts LightRAG letters: `i` (images), `t` (tables), `e`
(equations), `!` (skip KG), plus at most one chunking selector. The API/UI
selects the strategy for you and appends it to the multimodal flags (for
example `itR`).

### Embedding providers

- `local` (default) — dependency-free signed feature hashing over words and
  bigrams, L2-normalized. It works offline and approximates lexical overlap;
  it is **not** a semantic model.
- `ollama` — calls `POST {base_url}/api/embed`. Example:
  ```bash
  ollama pull qwen3-embedding:0.6b
  ```
  and set `provider: ollama`, `model: qwen3-embedding:0.6b`,
  `dimension: 1024`.
- `openai` — any OpenAI-compatible `POST {base_url}/embeddings` endpoint. Set
  `base_url`, `model`, `dimension`, and the key env named by
  `embedding.api_key_env` (`EMBEDDING_API_KEY` by default), or `api_key`
  directly in a local untracked config.

The embedder's dimension must match the vector store column. If you switch
provider/dimension with PostgreSQL, use a new `vector_table` name or truncate
the existing one.

### Persistent storage with PostgreSQL + pgvector

Default `memory` storage is zero-setup and resets on restart. For persistence:

```bash
make postgres-up    # docker compose --profile postgres up -d postgres
export GORETRIEVE_POSTGRES_DSN='postgres://goretrieve:goretrieve@localhost:5432/goretrieve?sslmode=disable'
GORETRIEVE_STORAGE=postgres go run ./cmd/rag serve
```

(or set `storage.backend: postgres` in `rag.yaml`). The adapter runs
`CREATE EXTENSION IF NOT EXISTS vector`, creates the KV and chunk vector tables
with an HNSW cosine index, and stores chunk metadata (doc id, file path, order)
for filtering.

### Answer generation

`POST /api/answer` retrieves chunks, assembles the token-budgeted context and
asks a Google ADK (Agent Development Kit for Go) answer agent to answer using
only that context, citing chunk labels like `[1]`. The agent uses ADK's
`llmagent` + `runner` orchestration with its OpenAI-compatible Chat Completions
model connector (`model/openaimodel`), so `llm.base_url`, `llm.model` and
`llm.api_key_env` remain DeepSeek/OpenAI-compatible. If `llm.enabled` is false
or the API key is missing, retrieval still works; `/api/answer` returns `200`
with `hits`/`context` and an `answer_error`, and the UI disables the answer
toggle with the reason.

## HTTP API

| Method | Path | Description |
|---|---|---|
| `GET` | `/api/health` | Liveness, version and uptime |
| `GET` | `/api/config` | Resolved non-secret config and capabilities |
| `GET` | `/api/stats` | Document/chunk/token counts and provider info |
| `GET` | `/api/documents` | List documents (`{"documents": [...], "count": n}`) |
| `POST` | `/api/documents/text` | Ingest pasted text: `{content, name?, doc_id?, strategy?, process_options?, chunk_token_size?, chunk_overlap_token_size?}` |
| `POST` | `/api/documents/file` | Multipart upload (`file` plus optional same fields as form values). Returns `{results, errors?, skipped?}`; ZIP archives expand into one result per entry (max 1000 entries, 1 GiB uncompressed, nesting depth 3), with duplicates reported in `skipped`. Add form field `async=1` to return `202` with an upload job snapshot instead |
| `GET` | `/api/uploads/:id` | Upload job status: `entries[]` with `pending`/`processing`/`passed`/`failed`/`skipped`, plus per-entry parser, chunks, tokens, doc id and error message; job `status` is `pending`/`running`/`completed`/`failed` |
| `GET` | `/api/documents/:id` | Document summary plus ordered chunks |
| `GET` | `/api/documents/:id/chunks` | Ordered chunks only |
| `DELETE` | `/api/documents/:id` | Delete document, chunks and vectors |
| `POST` | `/api/retrieve` | `{query, mode?, top_k?, doc_id?}` → hits, context, token usage |
| `POST` | `/api/answer` | Same payload → retrieval plus optional `answer`, `model` or `answer_error` |

Ingestion is content-addressed: text uses `doc_<content-hash>` and files use
`doc_<file-hash>` unless a `doc_id` is supplied. Re-ingesting identical content
replaces the document's chunks and vectors.

### Scope notes

- Retrieval currently operates over **chunks** with BM25, vector and hybrid
  modes. LightRAG entity/relation extraction and graph modes are not part of
  this service yet; `doc_status` and KV namespaces are already shaped for that
  downstream phase.
- Strategies `V` and `P`, and multimodal chunking, depend on the configured
  embedder and structured sidecars. With local hashing embeddings `V` is
  lexical rather than semantic; pasted text has no sidecars so `P` falls back.
- `memory` storage is per-process; use PostgreSQL for durable data across
  restarts.

## Parser engines

The ingestion layer parses files into streamed JSONL content blocks using three
engines:

| Engine | What it does | Needs Docling? |
|---|---|---|
| `basic` | Fast plain-text extraction (stdlib streaming; office/PDF via Go libraries) | No |
| `advanced` | Structured extraction: headings, lists, tables, sections, provenance | No |
| `docling` | Layout, OCR, table structure, reading order via docling-serve HTTP API | Yes |

### Quick start (Go parsers only)

```bash
go build ./...
go run ./cmd/rag ingest --dry-run -r ./documents
go run ./cmd/rag ingest -r -o extracted ./documents
```

### Optional Docling engine

Docling runs as a separate service (MIT licensed, no API key needed for local
OCR/layout/tables). The Go client talks to it over HTTP; Python is never
embedded in the Go binary.

```bash
docker compose up -d docling
curl -fsS http://localhost:5001/docs >/dev/null && echo "docling is up"
```

`rag.yaml` is loaded automatically by `rag ingest` and points at
`http://localhost:5001`. Useful commands:

```bash
make docling-up      # start docling-serve (CPU)
make docling-logs    # follow container logs
make docling-down    # stop the service
```

Check the resolved parser plan without parsing:

```bash
go run ./cmd/rag ingest --dry-run -r ./documents
# report.pdf   -> docling  (extension routing)
# policy.docx  -> advanced (extension routing)
# notes.txt    -> basic    (default parser)
```

If Docling is not running, files routed to it fail clearly; enable
`fallback.enabled` (or `--fallback`) only if you want them to try a lower
precedence engine.

### Optional OCR fallback

When Docling is unavailable, `rag.yaml` can route images and scanned PDFs to an
OpenAI-compatible vision model for OCR. The default configuration uses DeepSeek
via the `DEEPSEEK_API_KEY` environment variable; the key is never written to
`rag.yaml`:

```bash
export DEEPSEEK_API_KEY=...
go run ./cmd/rag ingest -r -o extracted ./documents
```

Scanned PDFs are rendered to page images with `pdftoppm` (poppler-utils) up to
`ocr.max_pages` pages and then transcribed. If OCR is disabled or the key is
missing, scanned PDFs fail with `no extractable text` instead of reporting an
empty successful document.

### Optional: DeepSeek for Docling VLM features

Docling's standard pipeline (layout, OCR, tables) uses local models and needs
no API key. Picture descriptions / VLM pipeline can optionally call an
OpenAI-compatible API such as DeepSeek:

1. Uncomment `DOCLING_SERVE_ENABLE_REMOTE_SERVICES` (and, if needed,
   `DOCLING_SERVE_ALLOW_CUSTOM_PICTURE_DESCRIPTION_CONFIG`) in `compose.yaml`
   and pass your key via `DEEPSEEK_API_KEY`.
2. Configure the VLM options under `docling.options` in `rag.yaml`.
3. Use a DeepSeek model that accepts image input.

The key stays on the Docling service side; the Go client only needs the
Docling endpoint (and optional `docling.api_key` if you protect docling-serve
with `DOCLING_SERVE_API_KEY`).

## Why keep Basic and Advanced if Docling can parse locally?

Docling is better at layout-heavy and scanned documents, but using it for
everything is not free:

- **Performance & footprint**: the Docling CPU image is ~4.4 GB and runs
  ML models per document. Text/Markdown/code/CSV/JSONL/XML parsing in Go is
  milliseconds and low-memory.
- **Streaming & large files**: the Go engines stream large inputs and write
  blocks incrementally. Docling returns a full JSON document over HTTP with a
  bounded response size, which is a poor fit for huge logs or data files.
- **Fidelity & determinism**: code blocks, Markdown, CSV, TSV and spreadsheet
  cells should be preserved exactly; local Go parsers do that without ML
  normalization.
- **Deployability**: Basic/Advanced need no Docker, Python, models or network.
- **Scaling**: cheap Go worker pools can parse many simple files; reserve the
  Docling service for PDFs, images, scans and complex layouts.
- **Routing flexibility**: you can still route everything to Docling by setting
  `default: docling` and removing routing entries — the architecture supports
  both hybrid and single-engine setups.
