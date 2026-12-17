"use client";

import Link from "next/link";
import { useEffect, useRef, useState, type DragEvent } from "react";
import {
  IconAlert,
  IconCheck,
  IconChevronRight,
  IconFile,
  IconLayers,
  IconSearch,
  IconUpload,
  IconX,
} from "@/components/icons";
import { CopyButton, ErrorBanner, PageHeader } from "@/components/ui";
import { api, type ConfigInfo, type IngestResult } from "@/lib/api";
import {
  chunkMethodLabel,
  fileExtension,
  formatBytes,
  formatDuration,
  formatNumber,
} from "@/lib/format";

type Tab = "text" | "file";

const strategies = [
  { value: "F", label: "Fixed token", desc: "Fixed-size token windows with overlap. Simple and predictable." },
  { value: "R", label: "Recursive", desc: "Splits on paragraphs, lines and sentences recursively. Good default." },
  { value: "V", label: "Semantic vector", desc: "Sentence-boundary splitting scored with the embedding model." },
  { value: "P", label: "Paragraph", desc: "Sidecar-aware paragraph chunking that preserves headings and blocks." },
];

function processString(images: boolean, tables: boolean, equations: boolean): string {
  let out = "";
  if (images) out += "i";
  if (tables) out += "t";
  if (equations) out += "e";
  return out;
}

export function IngestView() {
  const [config, setConfig] = useState<ConfigInfo | null>(null);
  const [tab, setTab] = useState<Tab>("text");
  const [name, setName] = useState("");
  const [content, setContent] = useState("");
  const [file, setFile] = useState<File | null>(null);
  const [dragActive, setDragActive] = useState(false);
  const [docID, setDocID] = useState("");
  const [strategy, setStrategy] = useState("");
  const [chunkSize, setChunkSize] = useState("");
  const [chunkOverlap, setChunkOverlap] = useState("");
  const [images, setImages] = useState(false);
  const [tables, setTables] = useState(false);
  const [equations, setEquations] = useState(false);
  const [submitting, setSubmitting] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [result, setResult] = useState<IngestResult | null>(null);
  const fileInputRef = useRef<HTMLInputElement>(null);

  useEffect(() => {
    let cancelled = false;
    api
      .config()
      .then((cfg) => {
        if (!cancelled) setConfig(cfg);
      })
      .catch(() => {
        // Config is only used for defaults/placeholders; ingestion surfaces its own errors.
      });
    return () => {
      cancelled = true;
    };
  }, []);

  const effectiveStrategy = strategy || config?.default_strategy || "R";
  const procFlags = processString(images, tables, equations);
  const effectiveProcess = procFlags + effectiveStrategy;

  function resetForm() {
    setContent("");
    setFile(null);
    setName("");
    setDocID("");
    setError(null);
  }

  function validateOptions(): { size?: number; overlap?: number; problem?: string } {
    let size: number | undefined;
    let overlap: number | undefined;
    if (chunkSize.trim() !== "") {
      const n = Number(chunkSize);
      if (!Number.isInteger(n) || n < 1) return { problem: "Chunk size must be a whole number of at least 1 token." };
      size = n;
    }
    if (chunkOverlap.trim() !== "") {
      const n = Number(chunkOverlap);
      if (!Number.isInteger(n) || n < 0) return { problem: "Chunk overlap must be a whole number of 0 or more tokens." };
      overlap = n;
    }
    const effectiveSize = size ?? config?.chunk_token_size ?? 1200;
    const effectiveOverlap = overlap ?? config?.chunk_overlap_token_size ?? 100;
    if (effectiveStrategy !== "V" && effectiveOverlap >= effectiveSize) {
      return { problem: "Overlap must be smaller than the chunk size." };
    }
    return { size, overlap };
  }

  async function submitText() {
    if (!content.trim()) {
      setError("Paste some text to ingest first.");
      return;
    }
    const { size, overlap, problem } = validateOptions();
    if (problem) {
      setError(problem);
      return;
    }
    setSubmitting(true);
    setError(null);
    setResult(null);
    try {
      const res = await api.ingestText({
        ...(name.trim() ? { name: name.trim() } : {}),
        ...(docID.trim() ? { doc_id: docID.trim() } : {}),
        content,
        strategy: effectiveStrategy,
        ...(procFlags ? { process_options: procFlags } : {}),
        ...(size !== undefined ? { chunk_token_size: size } : {}),
        ...(overlap !== undefined ? { chunk_overlap_token_size: overlap } : {}),
      });
      setResult(res);
      resetForm();
    } catch (err) {
      setError(err instanceof Error ? err.message : "Ingestion failed");
    } finally {
      setSubmitting(false);
    }
  }

  async function submitFile() {
    if (!file) {
      setError("Choose a file to upload first.");
      return;
    }
    const { size, overlap, problem } = validateOptions();
    if (problem) {
      setError(problem);
      return;
    }
    setSubmitting(true);
    setError(null);
    setResult(null);
    try {
      const fields: Record<string, string> = { strategy: effectiveStrategy };
      if (name.trim()) fields.name = name.trim();
      if (docID.trim()) fields.doc_id = docID.trim();
      if (procFlags) fields.process_options = procFlags;
      if (size !== undefined) fields.chunk_token_size = String(size);
      if (overlap !== undefined) fields.chunk_overlap_token_size = String(overlap);
      const res = await api.ingestFile(file, fields);
      setResult(res);
      resetForm();
    } catch (err) {
      setError(err instanceof Error ? err.message : "Upload failed");
    } finally {
      setSubmitting(false);
    }
  }

  function onDrop(e: DragEvent<HTMLDivElement>) {
    e.preventDefault();
    setDragActive(false);
    const dropped = e.dataTransfer.files?.[0];
    if (dropped) {
      setFile(dropped);
      setError(null);
    }
  }

  return (
    <div className="space-y-8">
      <PageHeader
        eyebrow="Pipeline"
        title="Ingest a document"
        description="Parse a document, split it into provenance-aware chunks, embed every chunk and write it to the retrieval index."
      />

      {result ? (
        <section className="card border-emerald-400/25 bg-emerald-400/[0.04] p-5 sm:p-6" aria-live="polite">
          <div className="flex flex-col gap-4 sm:flex-row sm:items-start sm:justify-between">
            <div className="flex items-start gap-3">
              <span className="mt-0.5 flex h-9 w-9 shrink-0 items-center justify-center rounded-xl bg-emerald-400/15 text-emerald-300">
                <IconCheck className="h-5 w-5" />
              </span>
              <div className="min-w-0">
                <h2 className="text-base font-semibold text-zinc-50">Document ingested</h2>
                <p className="mt-0.5 text-sm text-zinc-400">
                  {result.file_path} is chunked, embedded and ready to retrieve.
                </p>
              </div>
            </div>
            <div className="flex flex-wrap gap-2">
              <Link href={`/documents/${encodeURIComponent(result.doc_id)}`} className="btn btn-primary">
                View chunks
                <IconChevronRight className="h-4 w-4" />
              </Link>
              <Link
                href={`/search?doc_id=${encodeURIComponent(result.doc_id)}`}
                className="btn btn-secondary"
              >
                <IconSearch className="h-4 w-4" />
                Retrieve
              </Link>
            </div>
          </div>
          <div className="mt-5 grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
            <ResultStat label="Chunks" value={formatNumber(result.chunks)} />
            <ResultStat label="Tokens" value={formatNumber(result.tokens)} />
            <ResultStat label="Method" value={chunkMethodLabel(result.chunk_method)} hint={result.chunk_opts} />
            <ResultStat label="Duration" value={formatDuration(result.duration_ms)} />
          </div>
          <div className="mt-4 flex flex-wrap items-center gap-2 text-xs text-zinc-400">
            <span className="chip font-mono">
              <span className="text-zinc-500">id</span> {result.doc_id}
            </span>
            <CopyButton text={result.doc_id} label="Copy id" />
            {result.parse_engine ? (
              <span className="chip">
                parser <span className="text-zinc-100">{result.parse_engine}</span>
              </span>
            ) : null}
            {result.parse_format ? (
              <span className="chip">
                format <span className="text-zinc-100">{result.parse_format}</span>
              </span>
            ) : null}
            {result.mm_chunks ? (
              <span className="chip">
                multimodal <span className="text-zinc-100">{result.mm_chunks}</span>
              </span>
            ) : null}
          </div>
        </section>
      ) : null}

      <div className="grid gap-6 xl:grid-cols-[1fr_330px]">
        <section className="card overflow-hidden">
          <div className="flex items-center justify-between border-b border-white/[0.06] px-2 pt-2 sm:px-4">
            <div className="flex" role="tablist" aria-label="Ingestion source">
              <button
                type="button"
                role="tab"
                aria-selected={tab === "text"}
                onClick={() => {
                  setTab("text");
                  setError(null);
                }}
                className={`relative flex items-center gap-2 px-4 py-3 text-sm font-medium transition ${
                  tab === "text" ? "text-emerald-300" : "text-zinc-400 hover:text-zinc-200"
                }`}
              >
                <IconFile className="h-4 w-4" />
                Paste text
                {tab === "text" ? <span className="absolute inset-x-2 bottom-0 h-0.5 rounded-full bg-emerald-400" /> : null}
              </button>
              <button
                type="button"
                role="tab"
                aria-selected={tab === "file"}
                onClick={() => {
                  setTab("file");
                  setError(null);
                }}
                className={`relative flex items-center gap-2 px-4 py-3 text-sm font-medium transition ${
                  tab === "file" ? "text-emerald-300" : "text-zinc-400 hover:text-zinc-200"
                }`}
              >
                <IconUpload className="h-4 w-4" />
                Upload file
                {tab === "file" ? <span className="absolute inset-x-2 bottom-0 h-0.5 rounded-full bg-emerald-400" /> : null}
              </button>
            </div>
            <span className="hidden pr-2 text-[11px] text-zinc-500 sm:block">
              {config ? `storage: ${config.storage_backend}` : ""}
            </span>
          </div>

          <form
            className="space-y-6 p-5 sm:p-6"
            onSubmit={(e) => {
              e.preventDefault();
              if (tab === "text") void submitText();
              else void submitFile();
            }}
          >
            {error ? <ErrorBanner message={error} /> : null}

            {tab === "text" ? (
              <div className="space-y-4">
                <div className="grid gap-4 sm:grid-cols-2">
                  <div>
                    <label className="label" htmlFor="ingest-name">
                      Document name
                    </label>
                    <input
                      id="ingest-name"
                      className="field"
                      value={name}
                      onChange={(e) => setName(e.target.value)}
                      placeholder="leave-policy.txt"
                      autoComplete="off"
                    />
                  </div>
                  <div>
                    <label className="label" htmlFor="ingest-docid">
                      Document ID <span className="font-normal normal-case tracking-normal text-zinc-500">(optional)</span>
                    </label>
                    <input
                      id="ingest-docid"
                      className="field font-mono text-xs"
                      value={docID}
                      onChange={(e) => setDocID(e.target.value)}
                      placeholder="derived from content hash"
                      autoComplete="off"
                    />
                  </div>
                </div>
                <div>
                  <div className="mb-1.5 flex items-center justify-between">
                    <label className="label mb-0" htmlFor="ingest-content">
                      Content
                    </label>
                    <span className="text-[11px] text-zinc-500">
                      {formatNumber(content.length)} chars · {formatNumber(content.trim() ? content.trim().split(/\s+/).length : 0)} words
                    </span>
                  </div>
                  <textarea
                    id="ingest-content"
                    className="field min-h-[280px] resize-y font-mono text-[13px] leading-relaxed"
                    value={content}
                    onChange={(e) => setContent(e.target.value)}
                    placeholder={"Paste any text here…\n\nTip: use headings and blank lines to help recursive and paragraph chunking preserve structure."}
                    spellCheck={false}
                  />
                </div>
              </div>
            ) : (
              <div className="space-y-4">
                <div
                  role="button"
                  tabIndex={0}
                  aria-label="Choose or drop a file"
                  onClick={() => fileInputRef.current?.click()}
                  onKeyDown={(e) => {
                    if (e.key === "Enter" || e.key === " ") {
                      e.preventDefault();
                      fileInputRef.current?.click();
                    }
                  }}
                  onDragOver={(e) => {
                    e.preventDefault();
                    setDragActive(true);
                  }}
                  onDragLeave={() => setDragActive(false)}
                  onDrop={onDrop}
                  className={`flex cursor-pointer flex-col items-center justify-center gap-3 rounded-2xl border border-dashed px-6 py-10 text-center transition ${
                    dragActive
                      ? "border-emerald-400/60 bg-emerald-400/[0.08]"
                      : "border-white/15 bg-white/[0.02] hover:border-emerald-400/35 hover:bg-white/[0.04]"
                  }`}
                >
                  <input
                    ref={fileInputRef}
                    type="file"
                    className="hidden"
                    onChange={(e) => {
                      const next = e.target.files?.[0] ?? null;
                      setFile(next);
                      setError(null);
                      e.target.value = "";
                    }}
                  />
                  <span className="flex h-12 w-12 items-center justify-center rounded-2xl border border-white/10 bg-white/5 text-emerald-300">
                    <IconUpload className="h-5 w-5" />
                  </span>
                  <div>
                    <p className="text-sm font-medium text-zinc-100">
                      {dragActive ? "Drop the file to select it" : "Drop a file here, or click to browse"}
                    </p>
                    <p className="mt-1 text-xs text-zinc-500">
                      TXT, Markdown, CSV, Office, PDF, email, images and more — routed through the parser registry.
                    </p>
                  </div>
                </div>

                {file ? (
                  <div className="flex items-center gap-3 rounded-xl border border-white/10 bg-white/[0.03] px-4 py-3">
                    <span className="flex h-9 w-9 shrink-0 items-center justify-center rounded-lg border border-white/10 bg-white/5 text-[10px] font-semibold uppercase text-emerald-300">
                      {fileExtension(file.name).slice(0, 4)}
                    </span>
                    <div className="min-w-0 flex-1">
                      <p className="truncate text-sm font-medium text-zinc-100">{file.name}</p>
                      <p className="text-[11px] text-zinc-500">{formatBytes(file.size)}</p>
                    </div>
                    <button
                      type="button"
                      aria-label="Remove selected file"
                      className="btn-ghost rounded-lg p-1.5"
                      onClick={() => setFile(null)}
                    >
                      <IconX className="h-4 w-4" />
                    </button>
                  </div>
                ) : null}

                <div className="grid gap-4 sm:grid-cols-2">
                  <div>
                    <label className="label" htmlFor="upload-name">
                      Display name override <span className="font-normal normal-case tracking-normal text-zinc-500">(optional)</span>
                    </label>
                    <input
                      id="upload-name"
                      className="field"
                      value={name}
                      onChange={(e) => setName(e.target.value)}
                      placeholder={file ? file.name : "Defaults to the uploaded filename"}
                      autoComplete="off"
                    />
                  </div>
                  <div>
                    <label className="label" htmlFor="upload-docid">
                      Document ID <span className="font-normal normal-case tracking-normal text-zinc-500">(optional)</span>
                    </label>
                    <input
                      id="upload-docid"
                      className="field font-mono text-xs"
                      value={docID}
                      onChange={(e) => setDocID(e.target.value)}
                      placeholder="derived from file hash"
                      autoComplete="off"
                    />
                  </div>
                </div>
              </div>
            )}

            <div className="border-t border-white/[0.06] pt-5">
              <div className="mb-3 flex flex-wrap items-center justify-between gap-2">
                <h3 className="text-sm font-semibold text-zinc-100">Chunking strategy</h3>
                <span className="text-[11px] text-zinc-500">
                  Effective process options:{" "}
                  <code className="rounded bg-white/5 px-1.5 py-0.5 font-mono text-emerald-300">{effectiveProcess}</code>
                </span>
              </div>
              <div className="grid gap-2.5 sm:grid-cols-2">
                {strategies.map((item) => {
                  const active = item.value === effectiveStrategy;
                  return (
                    <button
                      key={item.value}
                      type="button"
                      onClick={() => setStrategy(item.value)}
                      aria-pressed={active}
                      className={`rounded-xl border p-3.5 text-left transition ${
                        active
                          ? "border-emerald-400/40 bg-emerald-400/[0.08] shadow-lg shadow-emerald-500/5"
                          : "border-white/[0.08] bg-white/[0.02] hover:border-white/20 hover:bg-white/[0.04]"
                      }`}
                    >
                      <span className="flex items-center gap-2">
                        <span
                          className={`flex h-6 w-6 items-center justify-center rounded-lg font-mono text-[11px] font-bold ${
                            active ? "bg-emerald-400 text-zinc-950" : "bg-white/10 text-zinc-300"
                          }`}
                        >
                          {item.value}
                        </span>
                        <span className="text-sm font-medium text-zinc-100">{item.label}</span>
                        {active && item.value === (config?.default_strategy ?? "R") ? (
                          <span className="ml-auto text-[10px] font-medium uppercase tracking-wider text-emerald-400/80">default</span>
                        ) : null}
                      </span>
                      <span className="mt-2 block text-xs leading-relaxed text-zinc-400">{item.desc}</span>
                    </button>
                  );
                })}
              </div>
            </div>

            <div className="grid gap-4 border-t border-white/[0.06] pt-5 sm:grid-cols-2">
              <div>
                <label className="label" htmlFor="chunk-size">
                  Chunk size (tokens)
                </label>
                <input
                  id="chunk-size"
                  type="number"
                  min={1}
                  step={1}
                  className="field"
                  value={chunkSize}
                  onChange={(e) => setChunkSize(e.target.value)}
                  placeholder={`${config?.chunk_token_size ?? 1200} (default)`}
                />
              </div>
              <div>
                <label className="label" htmlFor="chunk-overlap">
                  Overlap (tokens)
                </label>
                <input
                  id="chunk-overlap"
                  type="number"
                  min={0}
                  step={1}
                  className="field"
                  value={chunkOverlap}
                  onChange={(e) => setChunkOverlap(e.target.value)}
                  placeholder={`${config?.chunk_overlap_token_size ?? 100} (default)`}
                />
              </div>
            </div>

            <fieldset className="border-t border-white/[0.06] pt-5">
              <legend className="mb-1 text-sm font-semibold text-zinc-100">Multimodal analysis flags</legend>
              <p className="mb-3 text-xs text-zinc-500">
                Sidecar modalities are <code className="font-mono">i</code>mages, <code className="font-mono">t</code>ables and{" "}
                <code className="font-mono">e</code>quations. Enable only when sidecars are produced by a structured parser.
              </p>
              <div className="flex flex-wrap gap-2">
                {[
                  { key: "i", label: "Images", checked: images, set: setImages },
                  { key: "t", label: "Tables", checked: tables, set: setTables },
                  { key: "e", label: "Equations", checked: equations, set: setEquations },
                ].map((opt) => (
                  <label
                    key={opt.key}
                    className={`flex cursor-pointer items-center gap-2 rounded-xl border px-3 py-2 text-sm transition ${
                      opt.checked
                        ? "border-emerald-400/35 bg-emerald-400/[0.08] text-emerald-200"
                        : "border-white/10 bg-white/[0.02] text-zinc-300 hover:border-white/20"
                    }`}
                  >
                    <input
                      type="checkbox"
                      className="h-3.5 w-3.5 accent-emerald-400"
                      checked={opt.checked}
                      onChange={(e) => opt.set(e.target.checked)}
                    />
                    <span className="font-mono text-[11px] text-zinc-500">{opt.key}</span>
                    {opt.label}
                  </label>
                ))}
              </div>
            </fieldset>

            <div className="flex flex-col-reverse gap-3 border-t border-white/[0.06] pt-5 sm:flex-row sm:items-center sm:justify-between">
              <p className="text-xs text-zinc-500">
                {config
                  ? `${config.embedding_provider} embeddings · ${config.embedding_model} (${config.embedding_dimension}d)`
                  : "Loading pipeline configuration…"}
              </p>
              <div className="flex gap-2">
                <button type="button" className="btn btn-secondary" onClick={resetForm} disabled={submitting}>
                  Clear
                </button>
                <button type="submit" className="btn btn-primary" disabled={submitting}>
                  {submitting ? (
                    <>
                      <span className="h-4 w-4 animate-spin rounded-full border-2 border-zinc-950/30 border-t-zinc-950" />
                      Processing…
                    </>
                  ) : (
                    <>
                      <IconLayers className="h-4 w-4" />
                      Chunk &amp; index
                    </>
                  )}
                </button>
              </div>
            </div>
          </form>
        </section>

        <aside className="space-y-6">
          <section className="card p-5">
            <h2 className="text-sm font-semibold text-zinc-100">What happens on submit</h2>
            <ol className="mt-4 space-y-4">
              {[
                { title: "Parse & record blocks", desc: "Files are routed to a parser engine; structured output is written as LightRAG sidecars." },
                { title: "Chunk with provenance", desc: "The selected strategy splits content and backfills heading, page and block references." },
                { title: "Embed batches", desc: "Chunks are embedded in deterministic order and checked against the configured dimension." },
                { title: "Persist & index", desc: "text_chunks, chunks_vdb and doc_status are written; retrieval picks them up immediately." },
              ].map((step, i) => (
                <li key={step.title} className="flex gap-3">
                  <span className="flex h-6 w-6 shrink-0 items-center justify-center rounded-full border border-emerald-400/25 bg-emerald-400/10 text-[11px] font-semibold text-emerald-300">
                    {i + 1}
                  </span>
                  <div>
                    <p className="text-xs font-medium text-zinc-200">{step.title}</p>
                    <p className="mt-0.5 text-xs leading-relaxed text-zinc-500">{step.desc}</p>
                  </div>
                </li>
              ))}
            </ol>
          </section>

          <section className="card p-5">
            <div className="flex items-center gap-2 text-amber-300">
              <IconAlert className="h-4 w-4" />
              <h2 className="text-sm font-semibold">Notes</h2>
            </div>
            <ul className="mt-3 space-y-2.5 text-xs leading-relaxed text-zinc-400">
              <li>
                Plain pasted text uses the local hashing embedder unless <code className="font-mono text-zinc-300">embedding.provider</code> is switched to Ollama or an OpenAI-compatible endpoint in <code className="font-mono text-zinc-300">rag.yaml</code>.
              </li>
              <li>
                Strategy <span className="font-mono text-zinc-300">P</span> needs sidecar blocks; it automatically falls back to recursive chunking for pasted text.
              </li>
              <li>
                Re-ingesting the same content or file reuses its document ID and replaces existing chunks and vectors.
              </li>
            </ul>
          </section>
        </aside>
      </div>
    </div>
  );
}

function ResultStat({ label, value, hint }: { label: string; value: string; hint?: string }) {
  return (
    <div className="rounded-xl border border-white/[0.07] bg-zinc-950/40 px-4 py-3">
      <p className="text-[10px] font-semibold uppercase tracking-wider text-zinc-500">{label}</p>
      <p className="mt-1 truncate text-sm font-medium text-zinc-100">{value}</p>
      {hint ? <p className="mt-0.5 truncate font-mono text-[10px] text-zinc-500">{hint}</p> : null}
    </div>
  );
}
