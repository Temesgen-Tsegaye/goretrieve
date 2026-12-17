"use client";

import Link from "next/link";
import { useCallback, useEffect, useMemo, useState } from "react";
import {
  IconAlert,
  IconChevronRight,
  IconFile,
  IconLibrary,
  IconRefresh,
  IconSearch,
  IconTrash,
  IconUpload,
} from "@/components/icons";
import { EmptyState, ErrorBanner, PageHeader, Skeleton, StatusBadge, Spinner } from "@/components/ui";
import { api, type DocumentSummary } from "@/lib/api";
import {
  chunkMethodLabel,
  fileExtension,
  formatChars,
  formatNumber,
  formatTimestamp,
  shortDocID,
} from "@/lib/format";

export function DocumentsView() {
  const [docs, setDocs] = useState<DocumentSummary[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [filter, setFilter] = useState("");
  const [statusFilter, setStatusFilter] = useState("all");
  const [deleting, setDeleting] = useState<string | null>(null);

  const fetchDocs = useCallback(() => api.documents(), []);

  useEffect(() => {
    let cancelled = false;
    fetchDocs()
      .then((res) => {
        if (!cancelled) setDocs(res.documents);
      })
      .catch((err) => {
        if (!cancelled) setError(err instanceof Error ? err.message : "Failed to load documents");
      })
      .finally(() => {
        if (!cancelled) setLoading(false);
      });
    return () => {
      cancelled = true;
    };
  }, [fetchDocs]);

  async function refresh() {
    setLoading(true);
    setError(null);
    try {
      const res = await fetchDocs();
      setDocs(res.documents);
    } catch (err) {
      setError(err instanceof Error ? err.message : "Failed to load documents");
    } finally {
      setLoading(false);
    }
  }

  const statuses = useMemo(() => {
    const set = new Set<string>();
    docs.forEach((d) => set.add(d.status));
    return Array.from(set).sort();
  }, [docs]);

  const filtered = useMemo(() => {
    const q = filter.trim().toLowerCase();
    return docs.filter((doc) => {
      if (statusFilter !== "all" && doc.status !== statusFilter) return false;
      if (!q) return true;
      return (
        doc.file_path.toLowerCase().includes(q) ||
        doc.doc_id.toLowerCase().includes(q) ||
        (doc.parse_engine ?? "").toLowerCase().includes(q) ||
        (doc.chunk_method ?? "").toLowerCase().includes(q)
      );
    });
  }, [docs, filter, statusFilter]);

  async function removeDoc(doc: DocumentSummary) {
    const ok = window.confirm(
      `Delete "${doc.file_path}" and its ${formatNumber(doc.chunks_count)} chunks? This cannot be undone.`,
    );
    if (!ok) return;
    setDeleting(doc.doc_id);
    setError(null);
    try {
      await api.deleteDocument(doc.doc_id);
      setDocs((prev) => prev.filter((d) => d.doc_id !== doc.doc_id));
    } catch (err) {
      setError(err instanceof Error ? err.message : "Delete failed");
    } finally {
      setDeleting(null);
    }
  }

  return (
    <div className="space-y-8">
      <PageHeader
        eyebrow="Index"
        title="Document library"
        description="Every ingested document, its pipeline status and chunk count. Open a document to inspect headings, blocks and chunk boundaries."
        actions={
          <>
            <button type="button" className="btn btn-secondary" onClick={() => void refresh()} disabled={loading}>
              <IconRefresh className={`h-4 w-4 ${loading ? "animate-spin" : ""}`} />
              Refresh
            </button>
            <Link href="/ingest" className="btn btn-primary">
              <IconUpload className="h-4 w-4" />
              Ingest
            </Link>
          </>
        }
      />

      {error ? <ErrorBanner message={error} onRetry={() => void refresh()} /> : null}

      <section className="card overflow-hidden">
        <div className="flex flex-col gap-3 border-b border-white/[0.06] p-4 sm:flex-row sm:items-center sm:justify-between sm:px-5">
          <div className="relative flex-1 sm:max-w-sm">
            <IconSearch className="pointer-events-none absolute left-3 top-1/2 h-4 w-4 -translate-y-1/2 text-zinc-500" />
            <label className="sr-only" htmlFor="doc-filter">
              Filter documents
            </label>
            <input
              id="doc-filter"
              className="field pl-9"
              value={filter}
              onChange={(e) => setFilter(e.target.value)}
              placeholder="Filter by name, ID, engine or method"
              autoComplete="off"
            />
          </div>
          <div className="flex items-center gap-3">
            <label className="sr-only" htmlFor="status-filter">
              Filter by status
            </label>
            <select
              id="status-filter"
              className="field sm:w-40"
              value={statusFilter}
              onChange={(e) => setStatusFilter(e.target.value)}
            >
              <option value="all">All statuses</option>
              {statuses.map((s) => (
                <option key={s} value={s}>
                  {s.charAt(0).toUpperCase() + s.slice(1)}
                </option>
              ))}
            </select>
            <span className="shrink-0 text-xs text-zinc-500">
              {formatNumber(filtered.length)} / {formatNumber(docs.length)}
            </span>
          </div>
        </div>

        {loading && docs.length === 0 ? (
          <div className="space-y-3 p-5">
            {[0, 1, 2, 3].map((i) => (
              <Skeleton key={i} className="h-16 w-full" />
            ))}
          </div>
        ) : docs.length === 0 ? (
          <div className="p-5">
            <EmptyState
              icon={<IconLibrary className="h-5 w-5" />}
              title="No documents yet"
              description="Ingest pasted text or upload a document. Once chunked, it will appear here with full provenance."
              action={
                <Link href="/ingest" className="btn btn-primary">
                  <IconUpload className="h-4 w-4" />
                  Ingest a document
                </Link>
              }
            />
          </div>
        ) : filtered.length === 0 ? (
          <div className="p-5">
            <EmptyState
              icon={<IconSearch className="h-5 w-5" />}
              title="No documents match"
              description="Try a different search term or status filter."
              action={
                <button
                  type="button"
                  className="btn btn-secondary"
                  onClick={() => {
                    setFilter("");
                    setStatusFilter("all");
                  }}
                >
                  Clear filters
                </button>
              }
            />
          </div>
        ) : (
          <ul className="divide-y divide-white/[0.05]">
            {filtered.map((doc) => (
              <li key={doc.doc_id} className="flex items-center gap-3 px-4 py-4 transition hover:bg-white/[0.02] sm:px-5">
                <Link
                  href={`/documents/${encodeURIComponent(doc.doc_id)}`}
                  className="flex min-w-0 flex-1 items-center gap-3.5"
                >
                  <span className="flex h-10 w-10 shrink-0 items-center justify-center rounded-xl border border-white/10 bg-white/5 text-[10px] font-semibold uppercase text-zinc-400">
                    {fileExtension(doc.file_path).slice(0, 4)}
                  </span>
                  <span className="min-w-0 flex-1">
                    <span className="flex flex-wrap items-center gap-2">
                      <span className="truncate text-sm font-medium text-zinc-100">{doc.file_path}</span>
                      <StatusBadge status={doc.status} />
                    </span>
                    <span className="mt-1 flex flex-wrap items-center gap-x-2 gap-y-1 font-mono text-[11px] text-zinc-500">
                      <span title={doc.doc_id}>{shortDocID(doc.doc_id)}</span>
                      <span>·</span>
                      <span>{formatNumber(doc.chunks_count)} chunks</span>
                      <span>·</span>
                      <span>{formatChars(doc.content_length)}</span>
                      {doc.chunk_method ? (
                        <>
                          <span>·</span>
                          <span>{chunkMethodLabel(doc.chunk_method)}</span>
                        </>
                      ) : null}
                      {doc.process_start_time ? (
                        <>
                          <span>·</span>
                          <span>{formatTimestamp(doc.process_start_time)}</span>
                        </>
                      ) : null}
                    </span>
                    {doc.error_msg ? (
                      <span className="mt-1.5 flex items-start gap-1.5 text-[11px] text-rose-300">
                        <IconAlert className="mt-0.5 h-3 w-3 shrink-0" />
                        <span className="line-clamp-2">{doc.error_msg}</span>
                      </span>
                    ) : null}
                  </span>
                  <IconChevronRight className="hidden h-4 w-4 shrink-0 text-zinc-600 sm:block" />
                </Link>
                <button
                  type="button"
                  aria-label={`Delete ${doc.file_path}`}
                  title="Delete document"
                  onClick={() => void removeDoc(doc)}
                  disabled={deleting === doc.doc_id}
                  className="btn-ghost rounded-lg p-2 hover:bg-rose-500/10 hover:text-rose-300"
                >
                  {deleting === doc.doc_id ? <Spinner className="h-4 w-4" /> : <IconTrash className="h-4 w-4" />}
                </button>
              </li>
            ))}
          </ul>
        )}
      </section>

      <p className="flex items-center gap-2 text-xs text-zinc-600">
        <IconFile className="h-3.5 w-3.5" />
        Document IDs are content based by default, so ingesting the same content again replaces the existing chunks.
      </p>
    </div>
  );
}
