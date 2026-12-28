"use client";

import Link from "next/link";
import { useParams, useRouter } from "next/navigation";
import { useCallback, useEffect, useState } from "react";
import { IconAlert, IconArrowLeft, IconFile, IconLayers, IconPause, IconPlay, IconRefresh, IconTrash, IconUpload } from "@/components/icons";
import { IngestCanvas, ReplaceEntryDialog } from "@/components/ingest-canvas";
import { ConfirmDialog } from "@/components/confirm-dialog";
import { EmptyState, ErrorBanner, PageHeader, Skeleton } from "@/components/ui";
import { api, type IngestDetail, type IngestEntry } from "@/lib/api";
import { formatDuration, formatNumber, formatTimestamp } from "@/lib/format";

const STATUS_LABEL: Record<string, string> = {
  pending: "Pending",
  parsing: "Parsing",
  parsed: "Parsed",
  parsed_with_errors: "Parsed with errors",
  chunking: "Chunking",
  completed: "Completed",
  completed_with_errors: "Completed with errors",
  failed: "Failed",
};

function statusLabel(status: string): string {
  return STATUS_LABEL[status] ?? status.replaceAll("_", " ");
}

function entryDisplayName(entry: IngestEntry): string {
  if (entry.replacement_path) {
    const base = entry.replacement_path.split(/[\\/]/).pop();
    if (base) return base;
  }
  return entry.name || entry.file;
}

function parseState(entry: IngestEntry): string {
  if (entry.status === "skipped") return "Skipped";
  if (entry.status === "failed" && entry.failed_phase !== "chunk") return "Failed";
  if (entry.status === "pending") return "Pending";
  if (entry.status === "processing") return "Processing";
  if (entry.status === "parsed" || entry.status === "passed") return "Parsed";
  if (entry.status === "failed" && entry.failed_phase === "chunk") return "Parsed";
  return entry.status;
}

function chunkState(entry: IngestEntry): string {
  if (entry.paused) return "Paused";
  if (entry.status === "passed") return `Chunked · ${formatNumber(entry.chunks)} chunks`;
  if (entry.status === "parsed") return "Not chunked";
  if (entry.status === "failed" && entry.failed_phase === "chunk") return "Failed";
  return "—";
}

export function IngestDetailView() {
  const params = useParams();
  const router = useRouter();
  const rawId = params?.id;
  const rawParam = Array.isArray(rawId) ? rawId[0] : (rawId ?? "");
  let id = rawParam;
  try {
    id = decodeURIComponent(rawParam);
  } catch {
    id = rawParam;
  }

  const [detail, setDetail] = useState<IngestDetail | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [replacing, setReplacing] = useState<IngestEntry | null>(null);
  const [chunking, setChunking] = useState(false);
  const [downloading, setDownloading] = useState<string | null>(null);
  const [deletingEntry, setDeletingEntry] = useState<string | null>(null);
  const [pausingEntry, setPausingEntry] = useState<string | null>(null);
  const [deletingBatch, setDeletingBatch] = useState(false);
  const [pendingDelete, setPendingDelete] = useState<
    { kind: "entry"; entry: IngestEntry } | { kind: "batch" } | null
  >(null);
  const [view, setView] = useState<"tree" | "table">("table");

  const load = useCallback(async () => {
    if (!id) return;
    try {
      const res = await api.ingest(id);
      setDetail(res);
      setError(null);
    } catch (err) {
      setError(err instanceof Error ? err.message : "Failed to load ingest");
    } finally {
      setLoading(false);
    }
  }, [id]);

  useEffect(() => {
    let cancelled = false;
    api
      .ingest(id)
      .then((res) => {
        if (cancelled) return;
        setDetail(res);
        setError(null);
      })
      .catch((err) => {
        if (cancelled) return;
        setError(err instanceof Error ? err.message : "Failed to load ingest");
      })
      .finally(() => {
        if (!cancelled) setLoading(false);
      });
    return () => {
      cancelled = true;
    };
  }, [id]);

  const activeStatus = detail?.status === "pending" || detail?.status === "parsing" || detail?.status === "chunking";
  useEffect(() => {
    if (!activeStatus) return;
    const timer = window.setInterval(() => {
      void load();
    }, 1500);
    return () => window.clearInterval(timer);
  }, [activeStatus, load]);

  async function refresh() {
    setLoading(true);
    await load();
    setLoading(false);
  }

  async function startChunk() {
    if (!detail) return;
    setChunking(true);
    setError(null);
    try {
      await api.chunkIngest(detail.id, detail.strategy ? { strategy: detail.strategy } : {});
      await load();
    } catch (err) {
      setError(err instanceof Error ? err.message : "Chunking failed");
    } finally {
      setChunking(false);
    }
  }

  async function downloadOriginal(entry: IngestEntry) {
    if (!detail || !entry.id) return;
    setDownloading(entry.id);
    setError(null);
    try {
      const blob = await api.downloadIngestEntry(detail.id, entry.id);
      const url = URL.createObjectURL(blob);
      const a = document.createElement("a");
      a.href = url;
      a.download = entryDisplayName(entry);
      document.body.appendChild(a);
      a.click();
      a.remove();
      URL.revokeObjectURL(url);
    } catch (err) {
      setError(err instanceof Error ? err.message : "Download failed");
    } finally {
      setDownloading(null);
    }
  }

  function deleteEntry(entry: IngestEntry) {
    if (!detail || !entry.id) return;
    setPendingDelete({ kind: "entry", entry });
  }

  async function toggleEntryPause(entry: IngestEntry) {
    if (!detail || !entry.id) return;
    setPausingEntry(entry.id);
    setError(null);
    try {
      if (entry.paused) {
        await api.resumeIngestEntry(detail.id, entry.id);
      } else {
        await api.pauseIngestEntry(detail.id, entry.id);
      }
      await load();
    } catch (err) {
      setError(err instanceof Error ? err.message : "Failed to update pause state");
    } finally {
      setPausingEntry(null);
    }
  }

  async function performDeleteEntry(entry: IngestEntry) {
    if (!detail || !entry.id) return;
    setDeletingEntry(entry.id);
    setError(null);
    try {
      const res = await api.deleteIngestEntry(detail.id, entry.id);
      if (res.batch_deleted) {
        router.push("/ingest");
        return;
      }
      if (res.detail) setDetail(res.detail);
      else await load();
    } catch (err) {
      setError(err instanceof Error ? err.message : "Delete failed");
    } finally {
      setDeletingEntry(null);
      setPendingDelete(null);
    }
  }

  function deleteBatch() {
    if (!detail) return;
    setPendingDelete({ kind: "batch" });
  }

  async function performDeleteBatch() {
    if (!detail) return;
    setDeletingBatch(true);
    setError(null);
    try {
      await api.deleteIngest(detail.id);
      router.push("/ingest");
    } catch (err) {
      setError(err instanceof Error ? err.message : "Delete failed");
      setDeletingBatch(false);
      setPendingDelete(null);
    }
  }

  if (loading && !detail) {
    return (
      <div className="space-y-5">
        <Skeleton className="h-8 w-64" />
        <Skeleton className="h-36 w-full" />
        <Skeleton className="h-72 w-full" />
      </div>
    );
  }

  if (!detail) {
    return (
      <div className="space-y-5">
        <Link href="/ingest" className="btn-ghost -ml-2 inline-flex items-center gap-1.5 rounded-lg px-2 py-1 text-xs font-medium">
          <IconArrowLeft className="h-3.5 w-3.5" />
          Back to ingest
        </Link>
        <ErrorBanner message={error ?? "Ingest not found"} onRetry={() => void refresh()} />
      </div>
    );
  }

  const entries = detail.entries ?? [];
  const failed = entries.filter((e) => e.status === "failed");
  const parseFailedCount =
    detail.parse_failed_entries ?? failed.filter((e) => e.failed_phase !== "chunk").length;
  const chunkFailedCount =
    detail.chunk_failed_entries ?? failed.filter((e) => e.failed_phase === "chunk").length;
  const pausedCount = detail.paused_entries ?? entries.filter((e) => e.paused).length;
  const parsedEntries = entries.filter((e) => e.status === "parsed" && !e.paused);
  const canChunk =
    parsedEntries.length > 0 && (detail.status === "parsed" || detail.status === "parsed_with_errors");
  const showCanvas =
    detail.kind === "zip" ||
    entries.length > 1 ||
    entries.some((entry) => entry.kind === "zip" || (entry.relative_path || entry.file).includes("!"));

  return (
    <div className="space-y-8">
      <div>
        <Link href="/ingest" className="btn-ghost -ml-2 inline-flex items-center gap-1.5 rounded-lg px-2 py-1 text-xs font-medium">
          <IconArrowLeft className="h-3.5 w-3.5" />
          Back to ingest
        </Link>
      </div>

      <PageHeader
        eyebrow={`Ingest · ${detail.kind}`}
        title={detail.name}
        description={`${formatNumber(detail.total_entries ?? entries.length)} entries · ${formatNumber(detail.parsed_entries)} parsed · ${formatNumber(detail.chunked_entries)} indexed${pausedCount > 0 ? ` · ${formatNumber(pausedCount)} paused` : ""} · ${formatNumber(parseFailedCount)} ingest failed · ${formatNumber(chunkFailedCount)} chunk failed · ${statusLabel(detail.status)}`}
        actions={
          <>
            <button type="button" className="btn btn-secondary" onClick={() => void refresh()} disabled={loading}>
              <IconRefresh className={`h-4 w-4 ${loading ? "animate-spin" : ""}`} />
              Refresh
            </button>
            {canChunk ? (
              <button type="button" className="btn btn-primary" onClick={() => void startChunk()} disabled={chunking}>
                {chunking ? (
                  <span className="h-4 w-4 animate-spin rounded-full border-2 border-zinc-950/30 border-t-zinc-950" />
                ) : (
                  <IconLayers className="h-4 w-4" />
                )}
                Chunk {formatNumber(parsedEntries.length)} parsed
                {pausedCount > 0 ? ` (${formatNumber(pausedCount)} paused)` : ""}
                {parseFailedCount > 0 ? ` (${formatNumber(parseFailedCount)} ingest-failed skipped)` : ""}
              </button>
            ) : null}
            <button
              type="button"
              className="btn btn-danger"
              onClick={() => void deleteBatch()}
              disabled={deletingBatch}
            >
              {deletingBatch ? (
                <span className="h-4 w-4 animate-spin rounded-full border-2 border-rose-300/30 border-t-rose-300" />
              ) : (
                <IconTrash className="h-4 w-4" />
              )}
              Delete ingest
            </button>
            <Link href="/ingest" className="btn btn-primary">
              <IconUpload className="h-4 w-4" />
              New ingest
            </Link>
          </>
        }
      />

      {error ? <ErrorBanner message={error} onRetry={() => void refresh()} /> : null}

      <section className="grid gap-4 sm:grid-cols-2 lg:grid-cols-4">
        <InfoCard label="Status" value={statusLabel(detail.status)} hint={detail.phase} />
        <InfoCard label="Entries" value={formatNumber(detail.total_entries ?? entries.length)} hint={`${formatNumber(entries.length)} persisted`} />
        <InfoCard label="Indexed" value={formatNumber(detail.chunked_entries)} hint={`${formatNumber(parseFailedCount)} ingest failed · ${formatNumber(chunkFailedCount)} chunk failed`} />
        <InfoCard label="Duration" value={formatDuration(detail.duration_ms)} hint={formatTimestamp(detail.created_at)} />
      </section>

      {showCanvas ? (
        <div className="flex flex-wrap items-center justify-between gap-2 rounded-xl border border-white/[0.07] bg-white/[0.02] px-4 py-2.5">
          <p className="text-xs text-zinc-400">View all files as a flat table or as a nested tree canvas.</p>
          <div className="flex rounded-lg border border-white/10 p-0.5">
            {(["table", "tree"] as const).map((mode) => (
              <button
                key={mode}
                type="button"
                onClick={() => setView(mode)}
                className={`rounded-md px-3 py-1 text-xs font-medium transition ${
                  view === mode ? "bg-emerald-400/15 text-emerald-200" : "text-zinc-400 hover:text-zinc-200"
                }`}
              >
                {mode === "table" ? "Flat table" : "Nested tree canvas"}
              </button>
            ))}
          </div>
        </div>
      ) : null}

      {showCanvas && view === "tree" ? (
        <section className="card p-4 sm:p-5">
          <div className="mb-3 flex flex-wrap items-center justify-between gap-2">
            <div>
              <h2 className="text-sm font-semibold text-zinc-100">Canvas tree</h2>
              <p className="mt-0.5 text-xs text-zinc-500">
                Original file/zip names and nested paths are shown as a tree. Failed nodes open the surgical replacement dialog.
              </p>
            </div>
            <span className="chip">
              <span className="text-zinc-500">entries</span> {formatNumber(entries.length)}
            </span>
          </div>
          {entries.length === 0 ? (
            <EmptyState icon={<IconFile className="h-5 w-5" />} title="No entries recorded" description="This ingest has no persisted entries yet." />
          ) : (
            <IngestCanvas
              batchId={detail.id}
              batchName={detail.name}
              entries={entries}
              onDeleteEntry={deleteEntry}
              onPauseEntry={toggleEntryPause}
              onRefresh={async (next) => {
                if (next) setDetail(next);
                else await load();
              }}
            />
          )}
        </section>
      ) : null}

      {!showCanvas || view === "table" ? (
      <section className="card overflow-hidden">
        <div className="flex flex-col gap-1 border-b border-white/[0.06] px-5 py-4 sm:flex-row sm:items-center sm:justify-between sm:px-6">
          <div>
            <h2 className="text-sm font-semibold text-zinc-100">Entries & storage paths</h2>
            <p className="mt-0.5 text-xs text-zinc-500">Every file or nested archive entry with its stored/extracted paths.</p>
          </div>
          {failed.length > 0 ? (
            <span className="chip border-red-400/30 bg-red-400/10 text-red-200">
              <IconAlert className="h-3.5 w-3.5" />
              {formatNumber(failed.length)} failed
            </span>
          ) : null}
        </div>
        <div className="overflow-x-auto">
          <table className="w-full min-w-[980px] border-collapse text-left text-sm">
            <thead>
              <tr className="border-b border-white/[0.06] text-[10px] uppercase tracking-[0.14em] text-zinc-500">
                <th className="px-5 py-3 font-semibold sm:px-6">Entry</th>
                <th className="px-3 py-3 font-semibold">Parse</th>
                <th className="px-3 py-3 font-semibold">Chunk</th>
                <th className="px-5 py-3 text-right font-semibold sm:px-6">Actions</th>
              </tr>
            </thead>
            <tbody className="divide-y divide-white/[0.05]">
              {entries.map((entry, index) => (
                <tr key={entry.id ?? `${entry.file}-${index}`} className="align-top transition hover:bg-white/[0.02]">
                  <td className="px-5 py-3.5 sm:px-6">
                    <div className="max-w-[320px]">
                      <p className="truncate font-medium text-zinc-100" title={entry.file}>
                        {entryDisplayName(entry)}
                      </p>
                      <p className="mt-0.5 break-all font-mono text-[10px] text-zinc-500">{entry.relative_path || entry.file}</p>
                      {entry.error ? <p className="mt-1 break-words text-[11px] text-red-300">{entry.error}</p> : null}
                    </div>
                  </td>
                  <td className="px-3 py-3.5">
                    <span
                      className={`inline-flex rounded-full border px-2 py-0.5 text-[10px] font-semibold ${
                        parseState(entry) === "Failed"
                          ? "border-red-400/30 bg-red-400/10 text-red-300"
                          : parseState(entry) === "Parsed"
                            ? "border-emerald-400/25 bg-emerald-400/10 text-emerald-300"
                            : "border-white/10 bg-white/5 text-zinc-300"
                      }`}
                    >
                      {parseState(entry)}
                    </span>
                  </td>
                  <td className="px-3 py-3.5">
                    <span
                      className={`inline-flex rounded-full border px-2 py-0.5 text-[10px] font-semibold ${
                        chunkState(entry) === "Paused"
                          ? "border-violet-400/30 bg-violet-400/10 text-violet-200"
                          : chunkState(entry) === "Failed"
                            ? "border-red-400/30 bg-red-400/10 text-red-300"
                            : entry.status === "passed"
                              ? "border-emerald-400/25 bg-emerald-400/10 text-emerald-300"
                              : "border-white/10 bg-white/5 text-zinc-300"
                      }`}
                    >
                      {chunkState(entry)}
                    </span>
                  </td>
                  <td className="px-5 py-3.5 sm:px-6">
                    <div className="flex items-center justify-end gap-1.5">
                      {entry.id && (entry.storage_path || entry.replacement_path) ? (
                        <button
                          type="button"
                          className="btn btn-secondary px-3 py-1.5 text-xs"
                          onClick={() => void downloadOriginal(entry)}
                          disabled={downloading === entry.id}
                        >
                          <IconFile className="h-3.5 w-3.5" />
                          {downloading === entry.id ? "Downloading…" : "Download"}
                        </button>
                      ) : null}
                      {entry.id &&
                      (entry.status === "parsed" || entry.status === "pending" || entry.status === "processing") ? (
                        <button
                          type="button"
                          className="btn btn-secondary px-3 py-1.5 text-xs"
                          onClick={() => void toggleEntryPause(entry)}
                          disabled={pausingEntry === entry.id}
                          title={entry.paused ? "Resume this file" : "Pause this file"}
                        >
                          {pausingEntry === entry.id ? (
                            <span className="h-3.5 w-3.5 animate-spin rounded-full border-2 border-zinc-500/30 border-t-zinc-300" />
                          ) : entry.paused ? (
                            <IconPlay className="h-3.5 w-3.5" />
                          ) : (
                            <IconPause className="h-3.5 w-3.5" />
                          )}
                          {entry.paused ? "Resume" : "Pause"}
                        </button>
                      ) : null}
                      {entry.id && entry.status !== "pending" && entry.status !== "processing" ? (
                        <button
                          type="button"
                          className="btn btn-primary px-3 py-1.5 text-xs"
                          onClick={() => setReplacing(entry)}
                        >
                          {entry.status === "failed" ? "Replace" : "Update"}
                        </button>
                      ) : null}
                      {entry.status === "parsed" && canChunk ? (
                        <button
                          type="button"
                          className="btn btn-primary px-3 py-1.5 text-xs"
                          onClick={() => void startChunk()}
                          disabled={chunking}
                        >
                          {chunking ? "Chunking…" : "Chunk"}
                        </button>
                      ) : null}
                      {entry.id ? (
                        <button
                          type="button"
                          aria-label={`Delete ${entryDisplayName(entry)}`}
                          title="Delete entry"
                          className="btn-ghost rounded-lg p-2 hover:bg-rose-500/10 hover:text-rose-300"
                          disabled={deletingEntry === entry.id}
                          onClick={() => void deleteEntry(entry)}
                        >
                          {deletingEntry === entry.id ? (
                            <span className="h-3.5 w-3.5 animate-spin rounded-full border-2 border-rose-300/30 border-t-rose-300" />
                          ) : (
                            <IconTrash className="h-4 w-4" />
                          )}
                        </button>
                      ) : null}
                    </div>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </section>
      ) : null}

      {replacing ? (
        <ReplaceEntryDialog
          batchId={detail.id}
          entry={replacing}
          onClose={() => setReplacing(null)}
          onReplaced={async (next) => {
            setReplacing(null);
            setDetail(next);
          }}
        />
      ) : null}

      <ConfirmDialog
        open={pendingDelete !== null}
        title={
          pendingDelete?.kind === "batch"
            ? `Delete ingest "${detail.name}"?`
            : pendingDelete?.kind === "entry"
              ? `Delete "${entryDisplayName(pendingDelete.entry)}"?`
              : "Delete"
        }
        description={
          pendingDelete?.kind === "batch"
            ? "All extracted files, entries, original files and indexed chunks for this ingest will be permanently removed."
            : "This entry's extracted files, entry record and indexed chunks will be permanently removed."
        }
        confirmLabel="Delete"
        busy={deletingBatch || deletingEntry !== null}
        onCancel={() => setPendingDelete(null)}
        onConfirm={() => {
          if (pendingDelete?.kind === "batch") return performDeleteBatch();
          if (pendingDelete?.kind === "entry") return performDeleteEntry(pendingDelete.entry);
        }}
      />
    </div>
  );
}

function InfoCard({ label, value, hint }: { label: string; value: string; hint?: string }) {
  return (
    <div className="card px-5 py-4">
      <p className="text-[10px] font-semibold uppercase tracking-wider text-zinc-500">{label}</p>
      <p className="mt-1 truncate text-lg font-semibold tracking-tight text-zinc-50">{value}</p>
      {hint ? <p className="mt-0.5 text-[11px] text-zinc-500">{hint}</p> : null}
    </div>
  );
}
