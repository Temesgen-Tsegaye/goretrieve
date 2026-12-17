"use client";

import Link from "next/link";
import { useParams, useRouter } from "next/navigation";
import { useCallback, useEffect, useMemo, useState } from "react";
import {
  IconAlert,
  IconArrowLeft,
  IconChevronDown,
  IconChevronRight,
  IconFile,
  IconHash,
  IconLayers,
  IconRefresh,
  IconSearch,
  IconTrash,
} from "@/components/icons";
import { CopyButton, EmptyState, ErrorBanner, PageHeader, Skeleton, StatusBadge, Spinner } from "@/components/ui";
import { api, type DocumentDetail } from "@/lib/api";
import {
  chunkMethodLabel,
  formatChars,
  formatNumber,
  formatTimestamp,
  headingTrail,
} from "@/lib/format";

const SUMMARY_PREVIEW = 700;
const PAGE_SIZE = 20;

export function DocumentView() {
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

  const [detail, setDetail] = useState<DocumentDetail | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [deleting, setDeleting] = useState(false);
  const [filter, setFilter] = useState("");
  const [expanded, setExpanded] = useState<Set<string>>(new Set());
  const [visibleCount, setVisibleCount] = useState(PAGE_SIZE);

  const fetchDoc = useCallback(() => api.document(id), [id]);

  useEffect(() => {
    if (!id) return;
    let cancelled = false;
    fetchDoc()
      .then((res) => {
        if (cancelled) return;
        setDetail(res);
        setExpanded(new Set());
        setVisibleCount(PAGE_SIZE);
      })
      .catch((err) => {
        if (cancelled) return;
        setError(err instanceof Error ? err.message : "Failed to load document");
        setDetail(null);
      })
      .finally(() => {
        if (!cancelled) setLoading(false);
      });
    return () => {
      cancelled = true;
    };
  }, [fetchDoc, id]);

  async function refresh() {
    if (!id) return;
    setLoading(true);
    setError(null);
    try {
      const res = await fetchDoc();
      setDetail(res);
      setExpanded(new Set());
      setVisibleCount(PAGE_SIZE);
    } catch (err) {
      setError(err instanceof Error ? err.message : "Failed to load document");
      setDetail(null);
    } finally {
      setLoading(false);
    }
  }

  const totalTokens = useMemo(
    () => (detail ? detail.chunks.reduce((sum, c) => sum + (c.tokens || 0), 0) : 0),
    [detail],
  );

  const filteredChunks = useMemo(() => {
    if (!detail) return [];
    const q = filter.trim().toLowerCase();
    if (!q) return detail.chunks;
    return detail.chunks.filter((chunk) => {
      const trail = headingTrail(chunk.heading).toLowerCase();
      return (
        chunk.content.toLowerCase().includes(q) ||
        chunk.chunk_id.toLowerCase().includes(q) ||
        trail.includes(q)
      );
    });
  }, [detail, filter]);

  const visibleChunks = filteredChunks.slice(0, visibleCount);

  function toggleChunk(key: string) {
    setExpanded((prev) => {
      const next = new Set(prev);
      if (next.has(key)) next.delete(key);
      else next.add(key);
      return next;
    });
  }

  async function removeDocument() {
    if (!detail) return;
    const ok = window.confirm(
      `Delete "${detail.file_path}" and its ${formatNumber(detail.chunks_count)} chunks? This cannot be undone.`,
    );
    if (!ok) return;
    setDeleting(true);
    setError(null);
    try {
      await api.deleteDocument(detail.doc_id);
      router.push("/documents");
    } catch (err) {
      setError(err instanceof Error ? err.message : "Delete failed");
      setDeleting(false);
    }
  }

  return (
    <div className="space-y-8">
      <div>
        <Link
          href="/documents"
          className="btn-ghost -ml-2 inline-flex items-center gap-1.5 rounded-lg px-2 py-1 text-xs font-medium"
        >
          <IconArrowLeft className="h-3.5 w-3.5" />
          Back to library
        </Link>
      </div>

      <PageHeader
        eyebrow="Document"
        title={detail?.file_path ?? (loading ? "Loading document…" : "Document")}
        description={
          detail
            ? `${chunkMethodLabel(detail.chunk_method)} · ${formatNumber(detail.chunks_count)} chunks · ${formatChars(detail.content_length)}`
            : undefined
        }
        actions={
          detail ? (
            <>
              <Link
                href={`/search?doc_id=${encodeURIComponent(detail.doc_id)}`}
                className="btn btn-secondary"
              >
                <IconSearch className="h-4 w-4" />
                Retrieve from document
              </Link>
              <button
                type="button"
                className="btn btn-secondary"
                onClick={() => void refresh()}
                disabled={loading}
              >
                <IconRefresh className={`h-4 w-4 ${loading ? "animate-spin" : ""}`} />
                Refresh
              </button>
              <button type="button" className="btn btn-danger" onClick={() => void removeDocument()} disabled={deleting}>
                {deleting ? <Spinner className="h-4 w-4" /> : <IconTrash className="h-4 w-4" />}
                Delete
              </button>
            </>
          ) : (
            <button type="button" className="btn btn-secondary" onClick={() => void refresh()} disabled={loading}>
              <IconRefresh className={`h-4 w-4 ${loading ? "animate-spin" : ""}`} />
              Retry
            </button>
          )
        }
      />

      {error ? <ErrorBanner message={error} onRetry={detail ? undefined : () => void refresh()} /> : null}

      {loading && !detail ? (
        <div className="space-y-4">
          <Skeleton className="h-40 w-full rounded-2xl" />
          <Skeleton className="h-24 w-full rounded-2xl" />
          <Skeleton className="h-24 w-full rounded-2xl" />
        </div>
      ) : detail ? (
        <>
          {detail.status === "failed" && detail.error_msg ? (
            <div
              role="alert"
              className="flex items-start gap-3 rounded-2xl border border-rose-500/25 bg-rose-500/10 px-4 py-3.5 text-sm text-rose-200"
            >
              <IconAlert className="mt-0.5 h-4.5 w-4.5 shrink-0 text-rose-300" />
              <div className="min-w-0 flex-1 break-words">
                <p className="font-medium text-rose-100">Pipeline failed</p>
                <p className="mt-0.5 text-xs leading-relaxed text-rose-200/90">{detail.error_msg}</p>
              </div>
            </div>
          ) : null}

          <section className="card overflow-hidden">
            <div className="flex flex-col gap-3 border-b border-white/[0.06] px-5 py-4 sm:flex-row sm:items-center sm:justify-between sm:px-6">
              <div className="flex flex-wrap items-center gap-2.5">
                <StatusBadge status={detail.status} />
                <span className="font-mono text-xs text-zinc-400">{detail.doc_id}</span>
                <CopyButton text={detail.doc_id} label="Copy ID" />
              </div>
              <div className="flex flex-wrap items-center gap-2 text-xs text-zinc-500">
                {detail.process_end_time ? (
                  <>
                    <span>Processed</span>
                    <span className="text-zinc-300">{formatTimestamp(detail.process_end_time)}</span>
                  </>
                ) : null}
              </div>
            </div>

            {detail.content_summary ? (
              <blockquote className="border-b border-white/[0.06] bg-white/[0.015] px-5 py-4 text-sm leading-relaxed text-zinc-300 sm:px-6">
                <span className="mb-1 block text-[10px] font-semibold uppercase tracking-wider text-zinc-500">
                  Content preview
                </span>
                {detail.content_summary}
              </blockquote>
            ) : null}

            <dl className="grid gap-px bg-white/[0.06] sm:grid-cols-2 lg:grid-cols-4">
              <MetaItem icon={<IconLayers className="h-3.5 w-3.5" />} label="Chunks" value={formatNumber(detail.chunks.length)} />
              <MetaItem icon={<IconHash className="h-3.5 w-3.5" />} label="Chunk tokens" value={formatNumber(totalTokens)} />
              <MetaItem icon={<IconFile className="h-3.5 w-3.5" />} label="Content length" value={formatChars(detail.content_length)} />
              <MetaItem label="Chunk method" value={chunkMethodLabel(detail.chunk_method)} />
              <MetaItem label="Parser engine" value={detail.parse_engine || "—"} />
              <MetaItem label="Parse format" value={detail.parse_format || "—"} />
              <MetaItem label="Started" value={formatTimestamp(detail.process_start_time)} />
              <MetaItem label="Finished" value={formatTimestamp(detail.process_end_time)} />
            </dl>
            {detail.hard_fallback_split ? (
              <p className="border-t border-white/[0.06] px-5 py-3 text-xs text-amber-200/90 sm:px-6">
                Embedding-limit hard split applied: <span className="font-mono">{detail.hard_fallback_split}</span>
              </p>
            ) : null}
          </section>

          <section className="space-y-4">
            <div className="flex flex-col gap-3 sm:flex-row sm:items-end sm:justify-between">
              <div>
                <h2 className="text-lg font-semibold tracking-tight text-zinc-50">Chunks</h2>
                <p className="mt-0.5 text-xs text-zinc-500">
                  Ordered as stored in <code className="font-mono">text_chunks</code>, with heading and block provenance.
                </p>
              </div>
              <div className="relative w-full sm:w-72">
                <IconSearch className="pointer-events-none absolute left-3 top-1/2 h-4 w-4 -translate-y-1/2 text-zinc-500" />
                <label className="sr-only" htmlFor="chunk-filter">
                  Filter chunks
                </label>
                <input
                  id="chunk-filter"
                  className="field pl-9"
                  value={filter}
                  onChange={(e) => {
                    setFilter(e.target.value);
                    setVisibleCount(PAGE_SIZE);
                  }}
                  placeholder="Filter chunks by text or heading"
                  autoComplete="off"
                />
              </div>
            </div>

            {detail.chunks.length === 0 ? (
              <EmptyState
                icon={<IconLayers className="h-5 w-5" />}
                title="No chunks were produced"
                description="The document may have contained no extractable content, or the pipeline failed before chunking."
                action={
                  <Link href="/ingest" className="btn btn-primary">
                    Ingest another document
                  </Link>
                }
              />
            ) : filteredChunks.length === 0 ? (
              <EmptyState
                icon={<IconSearch className="h-5 w-5" />}
                title="No chunks match the filter"
                description="Try a different term."
                action={
                  <button type="button" className="btn btn-secondary" onClick={() => setFilter("")}>
                    Clear filter
                  </button>
                }
              />
            ) : (
              <>
                <div className="space-y-3">
                  {visibleChunks.map((chunk, index) => {
                    const key = chunk.chunk_id || `${chunk.chunk_order_index}-${index}`;
                    const isLong = chunk.content.length > SUMMARY_PREVIEW;
                    const isOpen = expanded.has(key);
                    const body = isLong && !isOpen ? `${chunk.content.slice(0, SUMMARY_PREVIEW)}…` : chunk.content;
                    const trail = headingTrail(chunk.heading);
                    return (
                      <article key={key} className="card overflow-hidden">
                        <header className="flex flex-wrap items-center gap-2 border-b border-white/[0.06] px-4 py-3 sm:px-5">
                          <span className="flex h-6 min-w-6 items-center justify-center rounded-lg bg-emerald-400/10 px-1.5 font-mono text-[11px] font-semibold text-emerald-300">
                            #{chunk.chunk_order_index + 1}
                          </span>
                          <span className="truncate font-mono text-[11px] text-zinc-500" title={chunk.chunk_id}>
                            {chunk.chunk_id}
                          </span>
                          <div className="ml-auto flex items-center gap-1.5">
                            <span className="chip">{formatNumber(chunk.tokens)} tokens</span>
                            <CopyButton text={chunk.content} label="Copy" />
                          </div>
                        </header>
                        {trail ? (
                          <div className="flex items-center gap-1.5 border-b border-white/[0.04] bg-white/[0.015] px-4 py-2 text-[11px] text-zinc-400 sm:px-5">
                            <IconChevronRight className="h-3 w-3 shrink-0 text-emerald-400/70" />
                            <span className="truncate">{trail}</span>
                          </div>
                        ) : null}
                        <div className="px-4 py-4 sm:px-5">
                          <pre className="whitespace-pre-wrap break-words font-sans text-[13px] leading-relaxed text-zinc-200">
                            {body}
                          </pre>
                          {isLong ? (
                            <button
                              type="button"
                              onClick={() => toggleChunk(key)}
                              className="btn-ghost mt-3 inline-flex items-center gap-1.5 rounded-lg px-2 py-1 text-xs"
                            >
                              <IconChevronDown className={`h-3.5 w-3.5 transition ${isOpen ? "rotate-180" : ""}`} />
                              {isOpen ? "Collapse chunk" : "Show full chunk"}
                            </button>
                          ) : null}
                        </div>
                        {chunk.sidecar ? (
                          <footer className="flex flex-wrap items-center gap-2 border-t border-white/[0.06] px-4 py-2.5 text-[11px] text-zinc-500 sm:px-5">
                            <span>Sidecar</span>
                            <span className="chip font-mono">{chunk.sidecar.type}</span>
                            <span className="font-mono">{chunk.sidecar.id}</span>
                            {chunk.sidecar.refs && chunk.sidecar.refs.length > 0 ? (
                              <span>
                                · {chunk.sidecar.refs.length} source {chunk.sidecar.refs.length === 1 ? "ref" : "refs"}
                              </span>
                            ) : null}
                          </footer>
                        ) : null}
                      </article>
                    );
                  })}
                </div>
                <div className="flex flex-col items-center gap-2 pt-1">
                  <p className="text-xs text-zinc-500">
                    Showing {formatNumber(visibleChunks.length)} of {formatNumber(filteredChunks.length)} chunks
                  </p>
                  {visibleChunks.length < filteredChunks.length ? (
                    <button
                      type="button"
                      className="btn btn-secondary"
                      onClick={() => setVisibleCount((n) => n + PAGE_SIZE)}
                    >
                      Show more chunks
                    </button>
                  ) : null}
                </div>
              </>
            )}
          </section>
        </>
      ) : null}
    </div>
  );
}

function MetaItem({ icon, label, value }: { icon?: React.ReactNode; label: string; value: string }) {
  return (
    <div className="bg-zinc-900/70 px-4 py-3.5 sm:px-5">
      <dt className="flex items-center gap-1.5 text-[10px] font-semibold uppercase tracking-wider text-zinc-500">
        {icon}
        {label}
      </dt>
      <dd className="mt-1 truncate text-sm text-zinc-100" title={value}>
        {value}
      </dd>
    </div>
  );
}
