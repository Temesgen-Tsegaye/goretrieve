"use client";

import Link from "next/link";
import { useCallback, useEffect, useState } from "react";
import {
  IconCpu,
  IconDatabase,
  IconGitBranch,
  IconHash,
  IconLayers,
  IconLibrary,
  IconRefresh,
  IconSearch,
  IconSparkles,
  IconUpload,
  IconZap,
} from "@/components/icons";
import { ErrorBanner, PageHeader, Skeleton } from "@/components/ui";
import { api, type ConfigInfo, type Stats } from "@/lib/api";
import { chunkMethodLabel, formatNumber } from "@/lib/format";

export function Dashboard() {
  const [stats, setStats] = useState<Stats | null>(null);
  const [config, setConfig] = useState<ConfigInfo | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);

  const fetchAll = useCallback(async () => {
    const [st, cfg] = await Promise.all([api.stats(), api.config()]);
    return { st, cfg };
  }, []);

  useEffect(() => {
    let cancelled = false;
    fetchAll()
      .then(({ st, cfg }) => {
        if (cancelled) return;
        setStats(st);
        setConfig(cfg);
      })
      .catch((err) => {
        if (!cancelled) setError(err instanceof Error ? err.message : "Failed to load workspace data");
      })
      .finally(() => {
        if (!cancelled) setLoading(false);
      });
    return () => {
      cancelled = true;
    };
  }, [fetchAll]);

  async function refresh() {
    setLoading(true);
    setError(null);
    try {
      const { st, cfg } = await fetchAll();
      setStats(st);
      setConfig(cfg);
    } catch (err) {
      setError(err instanceof Error ? err.message : "Failed to load workspace data");
    } finally {
      setLoading(false);
    }
  }

  const quickModes = config?.supported_modes ?? ["hybrid", "keyword", "vector"];

  return (
    <div className="space-y-8">
      <PageHeader
        eyebrow="Workspace"
        title="Overview"
        description="Ingest documents into a GraphRAG index, inspect chunks and entities, and retrieve grounded context with hybrid keyword, vector and graph search."
        actions={
          <button type="button" className="btn btn-secondary" onClick={() => void refresh()} disabled={loading}>
            <IconRefresh className={`h-4 w-4 ${loading ? "animate-spin" : ""}`} />
            Refresh
          </button>
        }
      />

      {error ? <ErrorBanner message={error} onRetry={() => void refresh()} /> : null}

      <section className="grid gap-4 sm:grid-cols-2 xl:grid-cols-4" aria-label="Index statistics">
        <StatCard
          icon={<IconLibrary className="h-4 w-4" />}
          label="Documents"
          value={loading && !stats ? null : formatNumber(stats?.documents)}
          hint={stats ? `${stats.storage === "memory" ? "in-memory" : stats.storage} storage` : " "}
        />
        <StatCard
          icon={<IconLayers className="h-4 w-4" />}
          label="Indexed chunks"
          value={loading && !stats ? null : formatNumber(stats?.chunks)}
          hint={
            stats
              ? `${chunkMethodLabel(config?.default_strategy ? mapStrategy(config.default_strategy) : undefined)} · ${formatNumber(stats.entities)} entities · ${formatNumber(stats.relations)} relations`
              : " "
          }
        />
        <StatCard
          icon={<IconHash className="h-4 w-4" />}
          label="Tokens"
          value={loading && !stats ? null : formatNumber(stats?.tokens)}
          hint={stats ? `${stats.embedding_dimension}-dim embeddings` : " "}
        />
        <StatCard
          icon={<IconSparkles className="h-4 w-4" />}
          label="Answer model"
          value={stats ? (stats.llm_available ? "Ready" : "Rules only") : null}
          hint={stats ? `${stats.llm_model}${stats.llm_available ? "" : " · key missing"}` : " "}
        />
      </section>

      <div className="grid gap-6 lg:grid-cols-3">
        <div className="space-y-6 lg:col-span-2">
          <section className="card overflow-hidden">
            <div className="border-b border-white/[0.06] px-5 py-4 sm:px-6">
              <div className="flex items-center gap-2.5">
                <span className="flex h-8 w-8 items-center justify-center rounded-xl bg-emerald-400/10 text-emerald-300">
                  <IconSearch className="h-4 w-4" />
                </span>
                <div>
                  <h2 className="text-sm font-semibold text-zinc-100">Quick retrieval</h2>
                  <p className="text-xs text-zinc-500">Ask a question or search for phrases across all chunks.</p>
                </div>
              </div>
            </div>
            <form action="/search" method="get" className="flex flex-col gap-3 px-5 py-5 sm:flex-row sm:px-6">
              <label className="sr-only" htmlFor="quick-query">
                Search query
              </label>
              <input
                id="quick-query"
                name="q"
                type="search"
                placeholder="e.g. What is the annual leave policy?"
                className="field flex-1"
                autoComplete="off"
              />
              <label className="sr-only" htmlFor="quick-mode">
                Retrieval mode
              </label>
              <select id="quick-mode" name="mode" defaultValue={config?.default_mode ?? "hybrid"} className="field sm:w-36">
                {quickModes.map((mode) => (
                  <option key={mode} value={mode}>
                    {mode.charAt(0).toUpperCase() + mode.slice(1)}
                  </option>
                ))}
              </select>
              <button type="submit" className="btn btn-primary sm:px-5">
                <IconSearch className="h-4 w-4" />
                Search
              </button>
            </form>
          </section>

        </div>

        <div className="space-y-6">
          <section className="card overflow-hidden">
            <div className="flex items-center gap-2.5 border-b border-white/[0.06] px-5 py-4">
              <span className="flex h-8 w-8 items-center justify-center rounded-xl bg-indigo-400/10 text-indigo-300">
                <IconCpu className="h-4 w-4" />
              </span>
              <div>
                <h2 className="text-sm font-semibold text-zinc-100">Pipeline configuration</h2>
                <p className="text-xs text-zinc-500">Resolved from rag.yaml</p>
              </div>
            </div>
            <dl className="space-y-0 px-5 py-2 text-sm">
              <ConfigRow label="Storage" value={config ? `${config.storage_backend}${config.storage_backend === "memory" ? " (in-memory)" : " + pgvector"}` : null} icon={<IconDatabase className="h-3.5 w-3.5" />} />
              <ConfigRow
                label="Graph"
                value={config ? (config.graph_enabled ? `${config.graph_backend} · ${config.graph_extraction} extraction` : "disabled") : null}
                icon={<IconGitBranch className="h-3.5 w-3.5" />}
              />
              <ConfigRow
                label="Embeddings"
                value={config ? `${config.embedding_provider} · ${config.embedding_model} · ${config.embedding_dimension}d` : null}
                icon={<IconLayers className="h-3.5 w-3.5" />}
              />
              <ConfigRow
                label="Default chunker"
                value={config ? `${config.default_strategy} · ${chunkMethodLabel(mapStrategy(config.default_strategy))} · ${config.chunk_token_size} tokens / ${config.chunk_overlap_token_size} overlap` : null}
                icon={<IconZap className="h-3.5 w-3.5" />}
              />
              <ConfigRow
                label="Retrieval"
                value={config ? `${config.default_mode} · top ${config.default_top_k} · vector ${config.vector_weight} / keyword ${config.keyword_weight} · ${formatNumber(config.token_budget)} token budget` : null}
                icon={<IconSearch className="h-3.5 w-3.5" />}
              />
              <ConfigRow
                label="Answer generation"
                value={config ? (config.llm_available ? `${config.llm_model} via OpenAI-compatible API` : `${config.llm_model} · ${config.llm_error ?? "unavailable"}`) : null}
                icon={<IconSparkles className="h-3.5 w-3.5" />}
              />
            </dl>
          </section>

          <section className="card overflow-hidden">
            <div className="border-b border-white/[0.06] px-5 py-4">
              <h2 className="text-sm font-semibold text-zinc-100">Jump back in</h2>
              <p className="text-xs text-zinc-500">Everything is stored in the chunk store and ready to query.</p>
            </div>
            <div className="grid gap-2 p-4">
              <Link href="/ingest" className="flex items-center justify-between rounded-xl border border-white/[0.07] bg-white/[0.02] px-4 py-3 text-sm text-zinc-200 transition hover:border-emerald-400/25 hover:bg-emerald-400/[0.06]">
                <span className="flex items-center gap-2.5">
                  <IconUpload className="h-4 w-4 text-emerald-300" />
                  Ingest text or upload a file
                </span>
                <span className="text-zinc-500">→</span>
              </Link>
              <Link href="/search" className="flex items-center justify-between rounded-xl border border-white/[0.07] bg-white/[0.02] px-4 py-3 text-sm text-zinc-200 transition hover:border-emerald-400/25 hover:bg-emerald-400/[0.06]">
                <span className="flex items-center gap-2.5">
                  <IconSearch className="h-4 w-4 text-emerald-300" />
                  Run a hybrid search
                </span>
                <span className="text-zinc-500">→</span>
              </Link>
            </div>
          </section>
        </div>
      </div>
    </div>
  );
}

function mapStrategy(strategy: string): string {
  switch (strategy.toUpperCase()) {
    case "F":
      return "fixed_token";
    case "R":
      return "recursive_character";
    case "V":
      return "semantic_vector";
    case "P":
      return "paragraph_semantic";
    case "C":
      return "custom_chunking_func";
    default:
      return strategy;
  }
}

function StatCard({
  icon,
  label,
  value,
  hint,
}: {
  icon: React.ReactNode;
  label: string;
  value: string | null;
  hint: string;
}) {
  return (
    <div className="card p-5">
      <div className="flex items-center justify-between">
        <span className="text-[11px] font-semibold uppercase tracking-wider text-zinc-500">{label}</span>
        <span className="flex h-8 w-8 items-center justify-center rounded-xl border border-white/[0.08] bg-white/[0.04] text-zinc-300">
          {icon}
        </span>
      </div>
      <div className="mt-3">
        {value === null ? (
          <Skeleton className="h-8 w-24" />
        ) : (
          <p className="text-2xl font-semibold tracking-tight text-zinc-50">{value}</p>
        )}
        <p className="mt-1 truncate text-xs text-zinc-500">{hint}</p>
      </div>
    </div>
  );
}

function ConfigRow({ label, value, icon }: { label: string; value: string | null; icon: React.ReactNode }) {
  return (
    <div className="flex items-start gap-3 border-b border-white/[0.05] py-3 last:border-b-0">
      <span className="mt-0.5 text-zinc-500">{icon}</span>
      <div className="min-w-0 flex-1">
        <dt className="text-[11px] font-medium uppercase tracking-wider text-zinc-500">{label}</dt>
        <dd className="mt-0.5 break-words text-xs leading-relaxed text-zinc-200">
          {value ?? <Skeleton className="h-4 w-40" />}
        </dd>
      </div>
    </div>
  );
}
