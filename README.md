# goretrieve

Memory-efficient document ingestion for a Go RAG system. It parses files into
streamed JSONL content blocks using three engines:

| Engine | What it does | Needs Docling? |
|---|---|---|
| `basic` | Fast plain-text extraction (stdlib streaming; office/PDF via Go libraries) | No |
| `advanced` | Structured extraction: headings, lists, tables, sections, provenance | No |
| `docling` | Layout, OCR, table structure, reading order via docling-serve HTTP API | Yes |

## Quick start (Go parsers only)

```bash
go build ./...
go run ./cmd/rag ingest --dry-run -r ./documents
go run ./cmd/rag ingest -r -o extracted ./documents
```

## Optional Docling engine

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
