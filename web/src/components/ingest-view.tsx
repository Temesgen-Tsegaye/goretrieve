"use client";

import Link from "next/link";
import { useCallback, useEffect, useRef, useState, type DragEvent } from "react";
import {
  IconAlert,
  IconCheck,
  IconChevronRight,
  IconFile,
  IconLayers,
  IconRefresh,
  IconSearch,
  IconTrash,
  IconUpload,
  IconX,
} from "@/components/icons";
import { useProject } from "@/components/project-provider";
import { ConfirmDialog } from "@/components/confirm-dialog";
import { IngestCanvas } from "@/components/ingest-canvas";
import { CopyButton, EmptyState, ErrorBanner, PageHeader, Skeleton } from "@/components/ui";
import {
  api,
  type ConfigInfo,
  type IngestBatch,
  type IngestBatchResult,
  type IngestEntry,
  type UploadJob,
} from "@/lib/api";
import {
  chunkMethodLabel,
  fileExtension,
  formatBytes,
  formatDuration,
  formatNumber,
  formatTimestamp,
  shortDocID,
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
  const { activeProject, activeProjectId } = useProject();
  const [config, setConfig] = useState<ConfigInfo | null>(null);
  const [ingests, setIngests] = useState<IngestBatch[]>([]);
  const [ingestsLoading, setIngestsLoading] = useState(true);
  const [ingestsError, setIngestsError] = useState<string | null>(null);
  const [chunkingIngest, setChunkingIngest] = useState<string | null>(null);
  const [deletingIngest, setDeletingIngest] = useState<string | null>(null);
  const [deletingEntry, setDeletingEntry] = useState<string | null>(null);
  const [pendingDelete, setPendingDelete] = useState<
    { kind: "ingest"; ingest: IngestBatch } | { kind: "entry"; entry: IngestEntry } | null
  >(null);

  const [drawerOpen, setDrawerOpen] = useState(false);
  const [tab, setTab] = useState<Tab>("file");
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
  const [result, setResult] = useState<IngestBatchResult | null>(null);
  const [uploadJob, setUploadJob] = useState<UploadJob | null>(null);
  const fileInputRef = useRef<HTMLInputElement>(null);
  const runRef = useRef(0);

  const loadIngests = useCallback(async () => {
    try {
      const res = await api.ingests();
      setIngests(res.ingests);
      setIngestsError(null);
    } catch (err) {
      setIngestsError(err instanceof Error ? err.message : "Failed to load ingest history");
    } finally {
      setIngestsLoading(false);
    }
  }, []);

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
    api
      .ingests()
      .then((res) => {
        if (cancelled) return;
        setIngests(res.ingests);
      })
      .catch((err) => {
        if (cancelled) return;
        setIngestsError(err instanceof Error ? err.message : "Failed to load ingest history");
      })
      .finally(() => {
        if (!cancelled) setIngestsLoading(false);
      });
    return () => {
      cancelled = true;
    };
  }, []);

  const effectiveStrategy = strategy || config?.default_strategy || "R";
  const procFlags = processString(images, tables, equations);
  const effectiveProcess = procFlags + effectiveStrategy;

  const parsedEntries = uploadJob?.entries.filter((e) => e.status === "parsed") ?? [];
  const showFileChunking = uploadJob?.status === "parsed" && parsedEntries.length > 0;

  function refreshIngests() {
    setIngestsLoading(true);
    void loadIngests();
  }

  async function chunkIngest(id: string) {
    setChunkingIngest(id);
    setIngestsError(null);
    try {
      await api.chunkIngest(id, {});
      for (let i = 0; i < 600; i++) {
        await sleep(700);
        const detail = await api.ingest(id);
        if (detail.status !== "pending" && detail.status !== "parsing" && detail.status !== "chunking") break;
      }
      await loadIngests();
    } catch (err) {
      setIngestsError(err instanceof Error ? err.message : "Chunking failed");
    } finally {
      setChunkingIngest(null);
    }
  }

  function deleteIngest(ingest: IngestBatch) {
    setPendingDelete({ kind: "ingest", ingest });
  }

  async function performDeleteIngest(ingest: IngestBatch) {
    setDeletingIngest(ingest.id);
    setIngestsError(null);
    try {
      await api.deleteIngest(ingest.id);
      if (uploadJob?.job_id === ingest.id) resetIngestFlow();
      await loadIngests();
    } catch (err) {
      setIngestsError(err instanceof Error ? err.message : "Delete failed");
    } finally {
      setDeletingIngest(null);
      setPendingDelete(null);
    }
  }

  function deleteUploadEntry(entry: IngestEntry) {
    if (!uploadJob?.job_id || !entry.id) return;
    setPendingDelete({ kind: "entry", entry });
  }

  async function performDeleteUploadEntry(entry: IngestEntry) {
    if (!uploadJob?.job_id || !entry.id) return;
    setDeletingEntry(entry.id);
    try {
      const res = await api.deleteIngestEntry(uploadJob.job_id, entry.id);
      if (res.batch_deleted) {
        resetIngestFlow();
        setDrawerOpen(false);
      } else {
        await refreshCurrentUploadJob();
      }
      await loadIngests();
    } catch (err) {
      setError(err instanceof Error ? err.message : "Delete failed");
    } finally {
      setDeletingEntry(null);
      setPendingDelete(null);
    }
  }

  function resetSourceForm() {
    setContent("");
    setFile(null);
    setName("");
    setDocID("");
    setError(null);
  }

  function resetIngestFlow() {
    runRef.current += 1;
    setSubmitting(false);
    resetSourceForm();
    setUploadJob(null);
    setResult(null);
  }

  function openDrawer() {
    if (!submitting && (uploadJob || result)) {
      resetIngestFlow();
    }
    setDrawerOpen(true);
  }

  function closeDrawer() {
    if (submitting) return;
    setDrawerOpen(false);
  }

  function switchTab(next: Tab) {
    setTab(next);
    setError(null);
    setResult(null);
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
    runRef.current += 1;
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
      setResult({ results: [res] });
      setContent("");
      setName("");
      setDocID("");
      refreshIngests();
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
    setSubmitting(true);
    setError(null);
    setResult(null);
    setUploadJob(null);
    const runId = ++runRef.current;
    try {
      // Parse-only submission: chunking options are not shown or applied until
      // the backend reports the file(s) as parsed and ready to chunk.
      const fields: Record<string, string> = {};
      if (name.trim()) fields.name = name.trim();
      if (docID.trim()) fields.doc_id = docID.trim();

      let job = await api.uploadFileJob(file, fields);
      if (runRef.current !== runId) return;
      if (!job.job_id) {
        throw new Error(
          "The API server returned an old upload response. Restart the backend (`rag serve`) so uploads use the streaming job endpoint.",
        );
      }
      setUploadJob(job);

      while (job.status === "pending" || job.status === "running") {
        await sleep(700);
        if (runRef.current !== runId) return;
        job = await api.uploadJob(job.job_id);
        if (runRef.current !== runId) return;
        setUploadJob(job);
      }

      if (job.status === "parsed") {
        setFile(null);
        setName("");
        setDocID("");
        setError(null);
        refreshIngests();
      }
    } catch (err) {
      setError(err instanceof Error ? err.message : "Upload failed");
    } finally {
      if (runRef.current === runId) setSubmitting(false);
    }
  }

  async function refreshCurrentUploadJob() {
    if (!uploadJob?.job_id) return;
    try {
      const updated = await api.uploadJob(uploadJob.job_id);
      setUploadJob(updated);
    } catch {
      // keep existing snapshot; the detail page can still show persistent state
    }
    refreshIngests();
  }

  async function submitChunk() {
    if (!uploadJob || uploadJob.status !== "parsed") {
      setError("Parse a file first. Chunking becomes available once parsing finishes.");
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
    const runId = ++runRef.current;
    const jobId = uploadJob.job_id;
    try {
      const payload: Record<string, unknown> = { strategy: effectiveStrategy };
      if (procFlags) payload.process_options = procFlags;
      if (size !== undefined) payload.chunk_token_size = size;
      if (overlap !== undefined) payload.chunk_overlap_token_size = overlap;

      let job = await api.chunkUploadJob(jobId, payload);
      if (runRef.current !== runId) return;
      setUploadJob(job);

      while (job.status === "pending" || job.status === "running") {
        await sleep(700);
        if (runRef.current !== runId) return;
        job = await api.uploadJob(jobId);
        if (runRef.current !== runId) return;
        setUploadJob(job);
      }

      if (job.status === "completed") {
        setResult({
          results: job.results ?? [],
          errors: job.errors,
          skipped: job.skipped,
        });
        refreshIngests();
      }
    } catch (err) {
      setError(err instanceof Error ? err.message : "Chunking failed");
    } finally {
      if (runRef.current === runId) setSubmitting(false);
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

  function chunkOptionsSection() {
    return (
      <div className="space-y-5">
        <div>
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

        <div className="grid gap-4 sm:grid-cols-2">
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

        <fieldset>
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
      </div>
    );
  }

  return (
    <div className="space-y-8">
      <PageHeader
        eyebrow={`Project · ${activeProject?.name ?? activeProjectId}`}
        title="Ingest"
        description="Upload a file or paste text. Every ingest is recorded and can be inspected from the ingest history table."
        actions={
          <>
            <button type="button" className="btn btn-secondary" onClick={refreshIngests} disabled={ingestsLoading}>
              <IconRefresh className={`h-4 w-4 ${ingestsLoading ? "animate-spin" : ""}`} />
              Refresh
            </button>
            <button type="button" className="btn btn-primary" onClick={openDrawer}>
              <IconUpload className="h-4 w-4" />
              Ingest file
            </button>
          </>
        }
      />

      {ingestsError ? <ErrorBanner message={ingestsError} onRetry={refreshIngests} /> : null}

      <section className="card overflow-hidden">
        <div className="flex flex-col gap-2 border-b border-white/[0.06] px-5 py-4 sm:flex-row sm:items-center sm:justify-between sm:px-6">
          <div>
            <h2 className="text-sm font-semibold text-zinc-100">Ingest history</h2>
            <p className="mt-0.5 text-xs text-zinc-500">
              Each upload / paste is an ingest record. Open one to inspect its nested file tree, storage paths and failed entries.
            </p>
          </div>
          <span className="text-[11px] text-zinc-500">{formatNumber(ingests.length)} ingests</span>
        </div>
        {ingestsLoading && ingests.length === 0 ? (
          <div className="space-y-3 p-5 sm:p-6">
            {[0, 1].map((i) => (
              <Skeleton key={i} className="h-12 w-full" />
            ))}
          </div>
        ) : ingests.length === 0 ? (
          <div className="p-5 sm:p-6">
            <EmptyState
              icon={<IconLayers className="h-5 w-5" />}
              title="No ingest history yet"
              description="Upload a file, zip archive or paste text to create the first ingest record."
              action={
                <button type="button" className="btn btn-primary" onClick={openDrawer}>
                  <IconUpload className="h-4 w-4" />
                  Ingest a file
                </button>
              }
            />
          </div>
        ) : (
          <div className="overflow-x-auto">
            <table className="w-full min-w-[760px] border-collapse text-left text-sm">
              <thead>
                <tr className="border-b border-white/[0.06] text-[10px] uppercase tracking-[0.14em] text-zinc-500">
                  <th className="px-5 py-3 font-semibold sm:px-6">Ingest name</th>
                  <th className="px-3 py-3 font-semibold">Type</th>
                  <th className="px-3 py-3 font-semibold">Status</th>
                  <th className="px-3 py-3 font-semibold">Entries</th>
                  <th className="px-3 py-3 font-semibold">Created</th>
                  <th className="px-5 py-3 text-right font-semibold sm:px-6">Actions</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-white/[0.05]">
                {ingests.map((ingest) => (
                  <tr key={ingest.id} className="transition hover:bg-white/[0.02]">
                    <td className="px-5 py-3.5 sm:px-6">
                      <Link
                        href={`/ingest/${encodeURIComponent(ingest.id)}`}
                        className="flex items-center gap-3"
                      >
                        <span className="flex h-9 w-9 shrink-0 items-center justify-center rounded-xl border border-white/10 bg-white/5 text-[10px] font-semibold uppercase text-emerald-300">
                          {ingest.kind === "zip" ? "ZIP" : ingest.kind === "text" ? "TXT" : fileExtension(ingest.name).slice(0, 4)}
                        </span>
                        <span className="min-w-0">
                          <span className="block truncate font-medium text-zinc-100 hover:text-emerald-300">{ingest.name}</span>
                          <span className="mt-0.5 block font-mono text-[10px] text-zinc-500">{shortDocID(ingest.id)}</span>
                        </span>
                      </Link>
                    </td>
                    <td className="px-3 py-3.5 font-mono text-xs text-zinc-400">{ingest.kind}</td>
                    <td className="px-3 py-3.5">
                      <span
                        className={`inline-flex rounded-full border px-2 py-0.5 text-[10px] font-semibold ${
                          ingest.status.includes("failed")
                            ? "border-red-400/30 bg-red-400/10 text-red-300"
                            : ingest.status.includes("error")
                              ? "border-amber-400/30 bg-amber-400/10 text-amber-200"
                              : ingest.status.includes("completed")
                                ? "border-emerald-400/25 bg-emerald-400/10 text-emerald-300"
                                : "border-sky-400/25 bg-sky-400/10 text-sky-300"
                        }`}
                      >
                        {ingest.status.replaceAll("_", " ")}
                      </span>
                    </td>
                    <td className="px-3 py-3.5 text-xs text-zinc-300">
                      {formatNumber(ingest.total_entries)} total ·{" "}
                      <span className="text-emerald-300">{formatNumber(ingest.chunked_entries || ingest.parsed_entries)} done</span>
                      {ingest.failed_entries ? (
                        <>
                          {" · "}
                          <span className="text-red-300">
                            {formatNumber(ingest.failed_entries)} failed
                            {ingest.parse_failed_entries || ingest.chunk_failed_entries ? (
                              <span className="text-zinc-500">
                                {" "}
                                ({formatNumber(ingest.parse_failed_entries ?? 0)} ingest ·{" "}
                                {formatNumber(ingest.chunk_failed_entries ?? 0)} chunk)
                              </span>
                            ) : null}
                          </span>
                        </>
                      ) : null}
                    </td>
                    <td className="px-3 py-3.5 text-xs text-zinc-500">{formatTimestamp(ingest.created_at)}</td>
                    <td className="px-5 py-3.5 sm:px-6">
                      <div className="flex items-center justify-end gap-1.5">
                        {(ingest.status === "parsed" || ingest.status === "parsed_with_errors") &&
                        ingest.parsed_entries > ingest.chunked_entries ? (
                          <button
                            type="button"
                            className="btn btn-primary px-3 py-1.5 text-xs"
                            onClick={() => void chunkIngest(ingest.id)}
                            disabled={chunkingIngest === ingest.id}
                          >
                            {chunkingIngest === ingest.id ? (
                              <span className="h-3.5 w-3.5 animate-spin rounded-full border-2 border-zinc-950/30 border-t-zinc-950" />
                            ) : (
                              <IconLayers className="h-3.5 w-3.5" />
                            )}
                            Chunk {formatNumber(ingest.parsed_entries - ingest.chunked_entries)}
                          </button>
                        ) : null}
                        {ingest.kind === "zip" ? (
                          <Link
                            href={`/ingest/${encodeURIComponent(ingest.id)}`}
                            className="btn btn-secondary px-3 py-1.5 text-xs"
                          >
                            View all
                            <IconChevronRight className="h-3.5 w-3.5" />
                          </Link>
                        ) : null}
                        <button
                          type="button"
                          aria-label={`Delete ingest ${ingest.name}`}
                          title="Delete ingest"
                          className="btn-ghost rounded-lg p-2 hover:bg-rose-500/10 hover:text-rose-300"
                          disabled={deletingIngest === ingest.id}
                          onClick={() => void deleteIngest(ingest)}
                        >
                          {deletingIngest === ingest.id ? (
                            <span className="h-3.5 w-3.5 animate-spin rounded-full border-2 border-rose-300/30 border-t-rose-300" />
                          ) : (
                            <IconTrash className="h-4 w-4" />
                          )}
                        </button>
                      </div>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </section>

      {drawerOpen ? (
        <div className="fixed inset-0 z-50 flex justify-end" role="dialog" aria-modal="true" aria-label="Ingest into project">
          <button
            type="button"
            aria-label="Close ingest drawer"
            className="absolute inset-0 bg-black/65 backdrop-blur-sm animate-fade-in"
            onClick={closeDrawer}
          />
          <aside className="relative flex h-full w-full max-w-3xl flex-col border-l border-white/10 bg-zinc-950 shadow-2xl animate-drawer-in">
            <div className="flex items-start justify-between gap-4 border-b border-white/[0.08] px-5 py-4 sm:px-6">
              <div>
                <p className="text-[10px] font-semibold uppercase tracking-[0.18em] text-emerald-400/80">
                  Project · {activeProject?.name ?? activeProjectId}
                </p>
                <h2 className="mt-1 text-lg font-semibold text-zinc-50">Ingest document</h2>
                <p className="mt-0.5 text-xs text-zinc-500">
                  File uploads stop after parsing. Chunking strategy is shown only when parsed documents are ready.
                </p>
              </div>
              <button
                type="button"
                aria-label="Close drawer"
                className="btn-ghost rounded-xl p-2"
                onClick={closeDrawer}
                disabled={submitting}
              >
                <IconX className="h-5 w-5" />
              </button>
            </div>

            <div className="border-b border-white/[0.06] px-5 pt-2 sm:px-6">
              <div className="flex" role="tablist" aria-label="Ingestion source">
                <button
                  type="button"
                  role="tab"
                  aria-selected={tab === "text"}
                  onClick={() => switchTab("text")}
                  disabled={submitting}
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
                  onClick={() => switchTab("file")}
                  disabled={submitting}
                  className={`relative flex items-center gap-2 px-4 py-3 text-sm font-medium transition ${
                    tab === "file" ? "text-emerald-300" : "text-zinc-400 hover:text-zinc-200"
                  }`}
                >
                  <IconUpload className="h-4 w-4" />
                  Upload file
                  {tab === "file" ? <span className="absolute inset-x-2 bottom-0 h-0.5 rounded-full bg-emerald-400" /> : null}
                </button>
              </div>
            </div>

            <div className="flex-1 space-y-6 overflow-y-auto p-5 sm:p-6">
              {error ? <ErrorBanner message={error} /> : null}

              {tab === "text" ? (
                <>
                  {result ? <IngestSummary batch={result} onReset={() => setResult(null)} /> : null}
                  <form
                    className="space-y-6"
                    onSubmit={(e) => {
                      e.preventDefault();
                      void submitText();
                    }}
                  >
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
                          {formatNumber(content.length)} chars ·{" "}
                          {formatNumber(content.trim() ? content.trim().split(/\s+/).length : 0)} words
                        </span>
                      </div>
                      <textarea
                        id="ingest-content"
                        className="field min-h-[220px] resize-y font-mono text-[13px] leading-relaxed"
                        value={content}
                        onChange={(e) => setContent(e.target.value)}
                        placeholder={"Paste any text here…\n\nTip: use headings and blank lines to help recursive and paragraph chunking preserve structure."}
                        spellCheck={false}
                      />
                    </div>

                    <div className="border-t border-white/[0.06] pt-5">
                      <div className="mb-4 rounded-xl border border-emerald-400/20 bg-emerald-400/[0.05] px-3.5 py-2.5 text-xs text-emerald-100/90">
                        Pasted text is raw content ready to chunk directly — no parser step is needed.
                      </div>
                      {chunkOptionsSection()}
                    </div>

                    <div className="flex flex-col-reverse gap-3 border-t border-white/[0.06] pt-5 sm:flex-row sm:items-center sm:justify-between">
                      <p className="text-xs text-zinc-500">
                        {config
                          ? `${config.embedding_provider} embeddings · ${config.embedding_model} (${config.embedding_dimension}d)`
                          : "Loading pipeline configuration…"}
                      </p>
                      <div className="flex gap-2">
                        <button type="button" className="btn btn-secondary" onClick={resetSourceForm} disabled={submitting}>
                          Clear
                        </button>
                        <button type="submit" className="btn btn-primary" disabled={submitting}>
                          {submitting ? (
                            <>
                              <span className="h-4 w-4 animate-spin rounded-full border-2 border-zinc-950/30 border-t-zinc-950" />
                              Chunking…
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
                </>
              ) : (
                <>
                  {!uploadJob && !result ? (
                    <form
                      className="space-y-6"
                      onSubmit={(e) => {
                        e.preventDefault();
                        void submitFile();
                      }}
                    >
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
                              TXT, Markdown, CSV, Office, PDF, email, images, ZIP archives and more — routed through the parser registry.
                              Archives are expanded and each entry becomes its own document.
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

                      <div className="flex flex-col-reverse gap-3 border-t border-white/[0.06] pt-5 sm:flex-row sm:items-center sm:justify-between">
                        <p className="text-xs text-zinc-500">
                          Step 1 of 2 · Parse only. Chunking options stay hidden until parsing finishes.
                        </p>
                        <button type="submit" className="btn btn-primary" disabled={submitting || !file}>
                          {submitting ? (
                            <>
                              <span className="h-4 w-4 animate-spin rounded-full border-2 border-zinc-950/30 border-t-zinc-950" />
                              Parsing…
                            </>
                          ) : (
                            <>
                              <IconUpload className="h-4 w-4" />
                              Parse file
                            </>
                          )}
                        </button>
                      </div>
                    </form>
                  ) : null}

                  {uploadJob ? (
                    <UploadJobPanel
                      job={uploadJob}
                      onRefresh={refreshCurrentUploadJob}
                      onDeleteEntry={deleteUploadEntry}
                    />
                  ) : null}

                  {showFileChunking ? (
                    <section className="card border-emerald-400/20 bg-emerald-400/[0.03] p-4 sm:p-5">
                      <div className="mb-4 flex items-start gap-3">
                        <span className="mt-0.5 flex h-8 w-8 shrink-0 items-center justify-center rounded-xl bg-emerald-400/15 text-emerald-300">
                          <IconLayers className="h-4 w-4" />
                        </span>
                        <div>
                          <h3 className="text-sm font-semibold text-emerald-100">Parsed and ready to chunk</h3>
                          <p className="mt-0.5 text-xs leading-relaxed text-zinc-400">
                            {formatNumber(parsedEntries.length)} parsed{" "}
                            {parsedEntries.length === 1 ? "document is" : "documents are"} ready. Chunking strategy is now
                            available.
                          </p>
                        </div>
                      </div>
                      {chunkOptionsSection()}
                      <div className="mt-5 flex justify-end border-t border-white/[0.06] pt-4">
                        <button type="button" className="btn btn-primary" onClick={() => void submitChunk()} disabled={submitting}>
                          {submitting ? (
                            <>
                              <span className="h-4 w-4 animate-spin rounded-full border-2 border-zinc-950/30 border-t-zinc-950" />
                              Chunking…
                            </>
                          ) : (
                            <>
                              <IconLayers className="h-4 w-4" />
                              Chunk &amp; index {formatNumber(parsedEntries.length)}{" "}
                              {parsedEntries.length === 1 ? "file" : "files"}
                            </>
                          )}
                        </button>
                      </div>
                    </section>
                  ) : null}

                  {result ? <IngestSummary batch={result} /> : null}

                  {uploadJob || result ? (
                    <div className="flex justify-end border-t border-white/[0.06] pt-4">
                      <button type="button" className="btn btn-secondary" onClick={resetIngestFlow} disabled={submitting}>
                        <IconX className="h-4 w-4" />
                        Start another ingest
                      </button>
                    </div>
                  ) : null}
                </>
              )}
            </div>
          </aside>
        </div>
      ) : null}

      <ConfirmDialog
        open={pendingDelete !== null}
        title={
          pendingDelete?.kind === "ingest"
            ? `Delete ingest "${pendingDelete.ingest.name}"?`
            : pendingDelete?.kind === "entry"
              ? `Delete "${pendingDelete.entry.name || pendingDelete.entry.file}"?`
              : "Delete"
        }
        description={
          pendingDelete?.kind === "ingest"
            ? "All extracted files, entries, original files and indexed chunks for this ingest will be permanently removed."
            : "This entry's extracted files, entry record and indexed chunks will be permanently removed."
        }
        confirmLabel="Delete"
        busy={deletingIngest !== null || deletingEntry !== null}
        onCancel={() => setPendingDelete(null)}
        onConfirm={() => {
          if (pendingDelete?.kind === "ingest") return performDeleteIngest(pendingDelete.ingest);
          if (pendingDelete?.kind === "entry") return performDeleteUploadEntry(pendingDelete.entry);
        }}
      />
    </div>
  );
}

function sleep(ms: number) {
  return new Promise<void>((resolve) => setTimeout(resolve, ms));
}

const ENTRY_STYLE: Record<IngestEntry["status"], { label: string; stroke: string; fill: string; text: string }> = {
  pending: { label: "Pending", stroke: "#71717a", fill: "rgba(113,113,122,0.12)", text: "#d4d4d8" },
  processing: { label: "Processing", stroke: "#38bdf8", fill: "rgba(56,189,248,0.12)", text: "#bae6fd" },
  parsed: { label: "Parsed", stroke: "#34d399", fill: "rgba(52,211,153,0.12)", text: "#a7f3d0" },
  passed: { label: "Passed", stroke: "#34d399", fill: "rgba(52,211,153,0.12)", text: "#a7f3d0" },
  failed: { label: "Failed", stroke: "#f87171", fill: "rgba(248,113,113,0.14)", text: "#fecaca" },
  skipped: { label: "Skipped", stroke: "#fbbf24", fill: "rgba(251,191,36,0.12)", text: "#fde68a" },
};

function UploadJobPanel({
  job,
  onRefresh,
  onDeleteEntry,
}: {
  job: UploadJob;
  onRefresh: () => void | Promise<void>;
  onDeleteEntry?: (entry: IngestEntry) => void | Promise<void>;
}) {
  const entries = job.entries ?? [];
  const counts = { parsed: 0, passed: 0, failed: 0, skipped: 0, processing: 0, pending: 0 };
  for (const entry of entries) {
    if (entry.status in counts) counts[entry.status as keyof typeof counts] += 1;
  }
  const running = job.status === "pending" || job.status === "running";
  const failed = job.status === "failed";
  const parsedReady = job.status === "parsed";
  const chunkPhase = job.phase === "chunk";
  const done = counts.parsed + counts.passed + counts.failed + counts.skipped;
  const failedEntries = entries.filter((entry) => entry.status === "failed");
  const parseFailedEntries = failedEntries.filter((entry) => entry.failed_phase !== "chunk");
  const chunkFailedEntries = failedEntries.filter((entry) => entry.failed_phase === "chunk");
  const skippedEntries = entries.filter((entry) => entry.status === "skipped");
  const title = failed
    ? chunkPhase
      ? "Chunking failed"
      : "Parsing failed"
    : running
      ? chunkPhase
        ? "Chunking & indexing…"
        : "Parsing archive…"
      : parsedReady
        ? "Parse complete"
        : "Chunking complete";
  const showCanvas =
    job.kind === "zip" ||
    entries.length > 1 ||
    entries.some((entry) => entry.kind === "zip" || (entry.relative_path || entry.file).includes("!"));

  return (
    <section className="card border-white/[0.08] p-5 sm:p-6" aria-live="polite">
      <div className="flex flex-col gap-4 lg:flex-row lg:items-start lg:justify-between">
        <div className="flex items-start gap-3">
          <span
            className={`mt-0.5 flex h-9 w-9 shrink-0 items-center justify-center rounded-xl ${
              failed
                ? "bg-red-400/15 text-red-300"
                : running
                  ? "bg-sky-400/15 text-sky-300"
                  : "bg-emerald-400/15 text-emerald-300"
            }`}
          >
            {failed ? (
              <IconAlert className="h-5 w-5" />
            ) : running ? (
              <span className="h-4 w-4 animate-spin rounded-full border-2 border-sky-300/30 border-t-sky-300" />
            ) : (
              <IconCheck className="h-5 w-5" />
            )}
          </span>
          <div className="min-w-0">
            <h2 className="text-base font-semibold text-zinc-50">{title}</h2>
            <p className="mt-0.5 text-sm text-zinc-400">
              {job.filename} · {formatNumber(done)} / {formatNumber(entries.length)} entries{" "}
              {parsedReady ? "parsed" : "finished"}: {formatNumber(counts.parsed)} parsed, {formatNumber(counts.passed)}{" "}
              indexed, {formatNumber(counts.failed)} failed, {formatNumber(counts.skipped)} skipped
              {job.duration_ms !== undefined ? ` · ${formatDuration(job.duration_ms)}` : ""}
            </p>
          </div>
        </div>
        {showCanvas ? (
          <div className="flex flex-wrap items-center gap-2 text-[11px] text-zinc-400">
            {(["parsed", "passed", "failed", "processing", "pending", "skipped"] as const).map((key) => (
              <span key={key} className="chip">
                <span
                  className="mr-1.5 inline-block h-2 w-2 rounded-full"
                  style={{ background: ENTRY_STYLE[key].stroke }}
                />
                {ENTRY_STYLE[key].label}
                <span className="ml-1 font-mono text-zinc-200">{formatNumber(counts[key])}</span>
              </span>
            ))}
          </div>
        ) : null}
      </div>

      {showCanvas ? (
        <div className="mt-5">
          <IngestCanvas
            batchId={job.job_id}
            batchName={job.filename}
            entries={entries}
            onRefresh={onRefresh}
            onDeleteEntry={onDeleteEntry}
            compact
          />
        </div>
      ) : null}

      {parseFailedEntries.length > 0 ? (
        <div className="mt-4 space-y-2">
          <h3 className="text-xs font-semibold uppercase tracking-wider text-red-300">
            Ingest failed files ({parseFailedEntries.length}) · skipped from chunking
          </h3>
          {parseFailedEntries.map((entry, i) => (
            <div
              key={`parse-failed-${i}-${entry.file}`}
              className="rounded-xl border border-red-400/25 bg-red-400/[0.07] px-3.5 py-2.5"
            >
              <div className="break-all font-mono text-xs font-medium text-red-100">{entry.file}</div>
              {entry.error ? (
                <div className="mt-1 break-words text-xs leading-relaxed text-red-200/80">{entry.error}</div>
              ) : null}
            </div>
          ))}
        </div>
      ) : null}

      {chunkFailedEntries.length > 0 ? (
        <div className="mt-4 space-y-2">
          <h3 className="text-xs font-semibold uppercase tracking-wider text-rose-300">
            Chunking failed files ({chunkFailedEntries.length}) · parsed but not indexed
          </h3>
          {chunkFailedEntries.map((entry, i) => (
            <div
              key={`chunk-failed-${i}-${entry.file}`}
              className="rounded-xl border border-rose-400/25 bg-rose-400/[0.07] px-3.5 py-2.5"
            >
              <div className="break-all font-mono text-xs font-medium text-rose-100">{entry.file}</div>
              {entry.error ? (
                <div className="mt-1 break-words text-xs leading-relaxed text-rose-200/80">{entry.error}</div>
              ) : null}
            </div>
          ))}
        </div>
      ) : null}

      {skippedEntries.length > 0 ? (
        <div className="mt-4 space-y-2">
          <h3 className="text-xs font-semibold uppercase tracking-wider text-amber-300">
            Skipped duplicates ({skippedEntries.length})
          </h3>
          {skippedEntries.map((entry, i) => (
            <div
              key={`skipped-${i}-${entry.file}`}
              className="rounded-xl border border-amber-400/20 bg-amber-400/[0.05] px-3.5 py-2"
            >
              <div className="break-all font-mono text-xs text-amber-100">{entry.file}</div>
              {entry.message ? <div className="mt-1 text-xs text-amber-200/70">{entry.message}</div> : null}
            </div>
          ))}
        </div>
      ) : null}

      {job.error && failedEntries.length === 0 ? (
        <p className="mt-4 rounded-xl border border-red-400/20 bg-red-400/[0.06] px-4 py-3 text-xs text-red-200">
          {job.error}
        </p>
      ) : null}
    </section>
  );
}

function IngestSummary({ batch, onReset }: { batch: IngestBatchResult; onReset?: () => void }) {
  const results = batch.results;
  const errors = batch.errors ?? [];
  const skipped = batch.skipped ?? [];
  const single = results.length === 1 ? results[0] : null;

  return (
    <section className="card border-emerald-400/25 bg-emerald-400/[0.04] p-5 sm:p-6" aria-live="polite">
      <div className="flex flex-col gap-4 sm:flex-row sm:items-start sm:justify-between">
        <div className="flex items-start gap-3">
          <span className="mt-0.5 flex h-9 w-9 shrink-0 items-center justify-center rounded-xl bg-emerald-400/15 text-emerald-300">
            <IconCheck className="h-5 w-5" />
          </span>
          <div className="min-w-0">
            <h2 className="text-base font-semibold text-zinc-50">
              {results.length <= 1 ? "Document ingested" : `${formatNumber(results.length)} documents ingested`}
            </h2>
            <p className="mt-0.5 text-sm text-zinc-400">
              {single
                ? `${single.file_path} is chunked, embedded and ready to retrieve.`
                : "Archive entries are chunked, embedded and ready to retrieve."}
            </p>
          </div>
        </div>
        {single ? (
          <div className="flex flex-wrap gap-2">
            <Link href={`/search?doc_id=${encodeURIComponent(single.doc_id)}`} className="btn btn-primary">
              <IconSearch className="h-4 w-4" />
              Retrieve
            </Link>
          </div>
        ) : null}
      </div>

      {single ? (
        <>
          <div className="mt-5 grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
            <ResultStat label="Chunks" value={formatNumber(single.chunks)} />
            <ResultStat label="Tokens" value={formatNumber(single.tokens)} />
            <ResultStat label="Method" value={chunkMethodLabel(single.chunk_method)} hint={single.chunk_opts} />
            <ResultStat label="Duration" value={formatDuration(single.duration_ms)} />
          </div>
          <div className="mt-4 flex flex-wrap items-center gap-2 text-xs text-zinc-400">
            <span className="chip font-mono">
              <span className="text-zinc-500">id</span> {single.doc_id}
            </span>
            <CopyButton text={single.doc_id} label="Copy id" />
            {single.parse_engine ? (
              <span className="chip">
                parser <span className="text-zinc-100">{single.parse_engine}</span>
              </span>
            ) : null}
            {single.parse_format ? (
              <span className="chip">
                format <span className="text-zinc-100">{single.parse_format}</span>
              </span>
            ) : null}
            {single.mm_chunks ? (
              <span className="chip">
                multimodal <span className="text-zinc-100">{single.mm_chunks}</span>
              </span>
            ) : null}
          </div>
        </>
      ) : (
        <ul className="mt-5 divide-y divide-white/[0.06] rounded-xl border border-white/[0.07] bg-zinc-950/30">
          {results.map((item, index) => (
            <li
              key={`${item.doc_id}-${index}`}
              className="flex flex-col gap-2 px-4 py-3 sm:flex-row sm:items-center sm:justify-between"
            >
              <div className="min-w-0">
                <p className="truncate text-sm font-medium text-zinc-100">{item.file_path}</p>
                <p className="mt-0.5 font-mono text-[11px] text-zinc-500">{item.doc_id}</p>
              </div>
              <div className="flex flex-wrap items-center gap-2 text-xs text-zinc-400">
                <span className="chip">{formatNumber(item.chunks)} chunks</span>
                <span className="chip">{formatNumber(item.tokens)} tokens</span>
                {item.parse_engine ? <span className="chip">{item.parse_engine}</span> : null}
              </div>
            </li>
          ))}
        </ul>
      )}

      {errors.length > 0 || skipped.length > 0 ? (
        <div className="mt-4 space-y-1.5 border-t border-white/[0.06] pt-4">
          {errors.map((issue, index) => (
            <p key={`error-${issue.file}-${index}`} className="text-xs text-red-300">
              <span className="font-mono text-red-200">{issue.file}</span>: {issue.message}
            </p>
          ))}
          {skipped.map((issue, index) => (
            <p key={`skipped-${issue.file}-${index}`} className="text-xs text-amber-300">
              <span className="font-mono text-amber-200">{issue.file}</span>: {issue.message}
            </p>
          ))}
        </div>
      ) : null}

      {onReset ? (
        <div className="mt-4 flex justify-end border-t border-white/[0.06] pt-4">
          <button type="button" className="btn btn-secondary" onClick={onReset}>
            Dismiss
          </button>
        </div>
      ) : null}
    </section>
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
