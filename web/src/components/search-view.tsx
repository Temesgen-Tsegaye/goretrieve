"use client";

import Link from "next/link";
import { useSearchParams } from "next/navigation";
import { useCallback, useEffect, useState, type FormEvent } from "react";
import {
  IconChevronDown,
  IconChevronRight,
  IconFile,
  IconLayers,
  IconSearch,
  IconSparkles,
} from "@/components/icons";
import { CopyButton, EmptyState, ErrorBanner, PageHeader, Skeleton, WarningBanner } from "@/components/ui";
import { api, type ConfigInfo, type RetrieveResult, type SearchHit } from "@/lib/api";
import { baseName, formatNumber, headingTrail, shortDocID } from "@/lib/format";

const EXAMPLES = [
  "What is the annual leave policy?",
  "How many unused leave days roll over?",
  "What are the expense report deadlines?",
];

interface ExecuteArgs {
  query: string;
  mode: string;
  topK: number;
  docID: string;
  answer: boolean;
}

function modeLabel(mode: string): string {
  switch (mode) {
    case "auto":
      return "Auto";
    case "hybrid":
      return "Hybrid";
    case "keyword":
      return "Keyword (BM25)";
    case "vector":
      return "Vector";
    case "graph":
      return "Graph (Neo4j)";
    case "global":
      return "Global (compiled summaries)";
    default:
      return mode;
  }
}

export function SearchView() {
  const searchParams = useSearchParams();
  const initialQuery = (searchParams.get("q") ?? "").trim();
  const initialDocID = searchParams.get("doc_id") ?? "";
  const initialTopK = searchParams.get("top_k") ?? "";

  const [query, setQuery] = useState(initialQuery);
  const [topKInput, setTopKInput] = useState(initialTopK);
  const [docID, setDocID] = useState(initialDocID);
  const [useAnswer, setUseAnswer] = useState(false);

  const [config, setConfig] = useState<ConfigInfo | null>(null);
  const [result, setResult] = useState<RetrieveResult | null>(null);
  const [loading, setLoading] = useState(() => initialQuery !== "");
  const [streaming, setStreaming] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [showContext, setShowContext] = useState(false);

  useEffect(() => {
    let cancelled = false;
    api
      .config()
      .then((cfg) => {
        if (!cancelled) setConfig(cfg);
      })
      .catch(() => {
        // Config is only used for defaults/placeholders; search surfaces its own errors.
      });
    return () => {
      cancelled = true;
    };
  }, []);

  const buildPayload = useCallback((args: ExecuteArgs) => {
    const payload: { query: string; mode: string; top_k?: number; doc_id?: string } = {
      query: args.query.trim(),
      mode: args.mode,
    };
    if (args.topK > 0) payload.top_k = args.topK;
    if (args.docID) payload.doc_id = args.docID;
    return payload;
  }, []);

  const fetchSearchResults = useCallback(
    async (args: ExecuteArgs): Promise<RetrieveResult> => api.retrieve(buildPayload(args)),
    [buildPayload],
  );

  async function executeSearch(args: ExecuteArgs) {
    const q = args.query.trim();
    if (!q) {
      setError("Enter a query first.");
      return;
    }
    setLoading(true);
    setError(null);
    setShowContext(false);
    if (args.answer) {
      setStreaming(true);
      let accumulated = "";
      try {
        await api.streamAnswer(buildPayload(args), {
          onMeta: (meta) => {
            setResult({ ...meta, answer: "" });
            setLoading(false);
          },
          onDelta: (text) => {
            accumulated += text;
            setResult((prev) => (prev ? { ...prev, answer: accumulated } : prev));
          },
          onDone: ({ answer, model }) => {
            const finalAnswer = answer || accumulated;
            setResult((prev) => (prev ? { ...prev, answer: finalAnswer, model } : prev));
          },
        });
      } catch (err) {
        const message = err instanceof Error ? err.message : "Answer failed";
        setError(message);
        setResult((prev) => (prev ? { ...prev, answer_error: message } : prev));
      } finally {
        setStreaming(false);
        setLoading(false);
      }
      return;
    }
    try {
      const res = await fetchSearchResults(args);
      setResult(res);
    } catch (err) {
      setResult(null);
      setError(err instanceof Error ? err.message : "Search failed");
    } finally {
      setLoading(false);
    }
  }

  useEffect(() => {
    if (initialQuery === "") return;
    const parsedK = Number.parseInt(initialTopK, 10);
    let cancelled = false;
    fetchSearchResults({
      query: initialQuery,
      mode: "auto",
      topK: Number.isFinite(parsedK) && parsedK > 0 ? parsedK : 0,
      docID: initialDocID,
      answer: false,
    })
      .then((res) => {
        if (!cancelled) setResult(res);
      })
      .catch((err) => {
        if (!cancelled) setError(err instanceof Error ? err.message : "Search failed");
      })
      .finally(() => {
        if (!cancelled) setLoading(false);
      });
    return () => {
      cancelled = true;
    };
  }, [initialQuery, initialDocID, initialTopK, fetchSearchResults]);

  const maxTopK = config?.max_top_k ?? 50;
  const defaultTopK = config?.default_top_k ?? 8;
  const llmAvailable = Boolean(config?.llm_available);
  const wantsAnswer = useAnswer && llmAvailable;

  function resolveTopK(): number | null {
    if (topKInput.trim() === "") return defaultTopK;
    const n = Number(topKInput);
    if (!Number.isInteger(n) || n < 1) return null;
    if (n > maxTopK) return null;
    return n;
  }

  function onSubmit(e: FormEvent<HTMLFormElement>) {
    e.preventDefault();
    const topK = resolveTopK();
    if (topK === null) {
      setError(`Top K must be a whole number between 1 and ${maxTopK}.`);
      return;
    }
    void executeSearch({ query, mode: "auto", topK, docID, answer: wantsAnswer });
  }

  function runExample(example: string) {
    setQuery(example);
    const topK = resolveTopK() ?? defaultTopK;
    void executeSearch({ query: example, mode: "auto", topK, docID, answer: wantsAnswer });
  }

  function clearDocFilter() {
    setDocID("");
  }

  return (
    <div className="space-y-8">
      <PageHeader
        eyebrow="Retrieval"
        title="Search"
        description="The retrieval agent chooses the best strategy for each question (keyword, vector, hybrid or graph) before searching your documents. Toggle answer generation to synthesize a cited response."
      />

      <section className="card overflow-hidden">
        <form onSubmit={onSubmit} className="space-y-4 p-5 sm:p-6">
          <div className="flex flex-col gap-3 lg:flex-row">
            <div className="relative flex-1">
              <IconSearch className="pointer-events-none absolute left-4 top-1/2 h-4.5 w-4.5 -translate-y-1/2 text-zinc-500" />
              <label className="sr-only" htmlFor="search-query">
                Query
              </label>
              <input
                id="search-query"
                className="field py-3.5 pl-11 text-[15px]"
                value={query}
                onChange={(e) => setQuery(e.target.value)}
                placeholder="Ask a question or search for a phrase…"
                autoComplete="off"
              />
            </div>
            <div className="flex gap-2">
              <button type="submit" className="btn btn-primary flex-1 py-3.5 lg:flex-none lg:px-6" disabled={loading}>
                {loading ? (
                  <>
                    <span className="h-4 w-4 animate-spin rounded-full border-2 border-zinc-950/30 border-t-zinc-950" />
                    {wantsAnswer ? "Answering…" : "Searching…"}
                  </>
                ) : (
                  <>
                    {wantsAnswer ? <IconSparkles className="h-4 w-4" /> : <IconSearch className="h-4 w-4" />}
                    {wantsAnswer ? "Answer question" : "Retrieve"}
                  </>
                )}
              </button>
            </div>
          </div>

          <div className="grid gap-4 border-t border-white/[0.06] pt-4 sm:grid-cols-2">
            <div>
              <span className="label">Retrieval strategy</span>
              <div className="flex items-center gap-2 rounded-xl border border-emerald-400/20 bg-emerald-400/[0.04] px-3.5 py-2.5 text-sm text-emerald-100">
                <IconSparkles className="h-4 w-4 shrink-0 text-emerald-300" />
                <span>Auto — agent chooses keyword, vector, hybrid or graph per question</span>
              </div>
            </div>
            <div>
              <label className="label" htmlFor="search-topk">
                Top K chunks
              </label>
              <input
                id="search-topk"
                type="number"
                min={1}
                max={maxTopK}
                step={1}
                className="field"
                value={topKInput}
                onChange={(e) => setTopKInput(e.target.value)}
                placeholder={`${defaultTopK} (default, max ${maxTopK})`}
              />
            </div>
          </div>

          <div className="flex flex-col gap-3 rounded-xl border border-white/[0.07] bg-white/[0.02] px-4 py-3.5 sm:flex-row sm:items-center sm:justify-between">
            <label className="flex cursor-pointer items-start gap-3">
              <input
                type="checkbox"
                className="mt-0.5 h-4 w-4 accent-emerald-400 disabled:cursor-not-allowed"
                checked={wantsAnswer}
                disabled={!llmAvailable}
                onChange={(e) => setUseAnswer(e.target.checked)}
              />
              <span>
                <span className="flex items-center gap-2 text-sm font-medium text-zinc-100">
                  <IconSparkles className="h-4 w-4 text-emerald-300" />
                  Generate an answer
                </span>
                <span className="mt-0.5 block text-xs leading-relaxed text-zinc-500">
                  {config
                    ? llmAvailable
                      ? `Retrieves chunks, then asks ${config.llm_model} to answer using only that context with citations.`
                      : `Answer generation unavailable: ${config.llm_error ?? "no API key configured"}. Retrieval still works.`
                    : "Checking answer model availability…"}
                </span>
              </span>
            </label>
            {wantsAnswer ? (
              <span className="chip shrink-0">
                model <span className="font-mono text-zinc-100">{config?.llm_model}</span>
              </span>
            ) : null}
          </div>

          <div className="flex flex-wrap items-center gap-2">
            <span className="text-[11px] text-zinc-500">Try:</span>
            {EXAMPLES.map((example) => (
              <button
                key={example}
                type="button"
                onClick={() => runExample(example)}
                disabled={loading}
                className="rounded-lg border border-white/[0.08] bg-white/[0.02] px-2.5 py-1 text-[11px] text-zinc-400 transition hover:border-emerald-400/30 hover:text-emerald-200 disabled:opacity-50"
              >
                {example}
              </button>
            ))}
          </div>
        </form>
      </section>

      {error ? <ErrorBanner message={error} /> : null}

      {loading ? (
        <div className="space-y-3" aria-live="polite" aria-busy="true">
          <Skeleton className="h-28 w-full rounded-2xl" />
          <Skeleton className="h-44 w-full rounded-2xl" />
          <Skeleton className="h-44 w-full rounded-2xl" />
        </div>
      ) : result ? (
        <div className="space-y-5">
          {typeof result.answer === "string" ? (
            <section className="card border-emerald-400/25 bg-emerald-400/[0.035] p-5 sm:p-6">
              <div className="mb-3 flex flex-wrap items-center justify-between gap-2">
                <div className="flex items-center gap-2.5">
                  <span className="flex h-8 w-8 items-center justify-center rounded-xl bg-emerald-400/15 text-emerald-300">
                    <IconSparkles className="h-4.5 w-4.5" />
                  </span>
                  <div>
                    <h2 className="text-sm font-semibold text-zinc-50">Generated answer</h2>
                    <p className="text-[11px] text-zinc-500">
                      Grounded in the {result.hits.length} retrieved {result.hits.length === 1 ? "chunk" : "chunks"} below
                      {result.model ? ` · ${result.model}` : ""}
                      {streaming ? " · streaming…" : ""}
                    </p>
                  </div>
                </div>
                <CopyButton text={result.answer} label="Copy answer" />
              </div>
              <div className="whitespace-pre-wrap text-sm leading-7 text-zinc-100">
                {result.answer}
                {streaming ? <span className="ml-0.5 inline-block animate-pulse text-emerald-300">▍</span> : null}
              </div>
            </section>
          ) : null}

          {result.answer_error ? (
            <WarningBanner message={`Answer generation failed: ${result.answer_error}`} />
          ) : null}

          <section className="card flex flex-col gap-3 p-4 sm:flex-row sm:items-center sm:justify-between sm:px-5">
            <div className="flex flex-wrap items-center gap-2 text-xs text-zinc-400">
              <span className="chip border-emerald-400/20 bg-emerald-400/10 text-emerald-300">
                Auto → {modeLabel(result.mode)}
              </span>
              {result.mode_reason ? (
                <span className="chip max-w-md truncate" title={result.mode_reason}>
                  {result.mode_reason}
                </span>
              ) : null}
              {result.summaries && result.summaries.length > 0 ? (
                <span className="chip border-sky-400/25 bg-sky-400/10 text-sky-200">
                  {result.summaries.length} compiled {result.summaries.length === 1 ? "summary" : "summaries"}
                </span>
              ) : null}
              {result.graph_context && (result.graph_context.entities.length > 0 || result.graph_context.relations.length > 0) ? (
                <span className="chip border-indigo-400/25 bg-indigo-400/10 text-indigo-200">
                  {result.graph_context.entities.length} entities · {result.graph_context.relations.length} relations
                </span>
              ) : null}
              <span className="chip">{formatNumber(result.hits.length)} hits</span>
              <span className="chip">{formatNumber(result.tokens)} context tokens</span>
              <span className="chip">{formatNumber(result.took_ms)} ms</span>
              {docID ? (
                <button
                  type="button"
                  onClick={clearDocFilter}
                  className="rounded-lg border border-white/10 bg-white/5 px-2 py-1 text-[11px] text-zinc-300 transition hover:bg-white/10"
                  title="Remove document filter"
                >
                  filtered to document ✕
                </button>
              ) : null}
            </div>
            <div className="flex items-center gap-1.5">
              <button
                type="button"
                className="btn btn-secondary px-3 py-1.5 text-xs"
                onClick={() => setShowContext((v) => !v)}
              >
                <IconChevronDown className={`h-3.5 w-3.5 transition ${showContext ? "rotate-180" : ""}`} />
                {showContext ? "Hide prompt context" : "Show prompt context"}
              </button>
              <CopyButton text={result.context} label="Copy context" />
            </div>
          </section>

          {showContext ? (
            <section className="card overflow-hidden">
              <div className="flex items-center justify-between border-b border-white/[0.06] px-4 py-3 sm:px-5">
                <h2 className="text-xs font-semibold uppercase tracking-wider text-zinc-400">
                  Assembled context sent to the answer model
                </h2>
                <span className="font-mono text-[11px] text-zinc-500">{formatNumber(result.tokens)} tokens</span>
              </div>
              <pre className="max-h-[420px] overflow-auto whitespace-pre-wrap break-words px-4 py-4 font-mono text-xs leading-relaxed text-zinc-300 sm:px-5">
                {result.context}
              </pre>
            </section>
          ) : null}

          {result.summaries && result.summaries.length > 0 ? (
            <section className="space-y-3">
              <div className="flex items-baseline justify-between">
                <h2 className="text-lg font-semibold tracking-tight text-zinc-50">Compiled dataset summaries</h2>
                <span className="text-xs text-zinc-500">
                  {result.summaries.length} knowledge {result.summaries.length === 1 ? "node" : "nodes"}
                </span>
              </div>
              <div className="grid gap-3 md:grid-cols-2">
                {result.summaries.map((summary) => (
                  <article key={summary.summary_id} className="card p-4">
                    <div className="flex items-center justify-between gap-2">
                      <span className="chip border-sky-400/20 bg-sky-400/10 font-mono text-sky-200">
                        {summary.kind} · level {summary.level}
                      </span>
                      <span className="font-mono text-[11px] text-zinc-500">{summary.score.toFixed(3)}</span>
                    </div>
                    <h3 className="mt-2 text-sm font-semibold text-zinc-100">{summary.title}</h3>
                    <p className="mt-1.5 whitespace-pre-wrap text-xs leading-relaxed text-zinc-300">{summary.summary}</p>
                  </article>
                ))}
              </div>
            </section>
          ) : null}

          <section className="space-y-3">
            <div className="flex items-baseline justify-between">
              <h2 className="text-lg font-semibold tracking-tight text-zinc-50">Retrieved chunks</h2>
              <span className="text-xs text-zinc-500">
                query: <span className="text-zinc-300">&ldquo;{result.query}&rdquo;</span>
              </span>
            </div>

            {result.hits.length === 0 ? (
              <EmptyState
                icon={<IconSearch className="h-5 w-5" />}
                title="No matching chunks"
                description="Try a different phrasing, switch the retrieval mode, or clear the document filter."
                action={
                  <button type="button" className="btn btn-secondary" onClick={() => void executeSearch({
                    query: result.query,
                    mode: "auto",
                    topK: defaultTopK,
                    docID: "",
                    answer: false,
                  })}>
                    Retry auto search on all documents
                  </button>
                }
              />
            ) : (
              result.hits.map((hit, index) => <HitCard key={`${hit.chunk_id}-${index}`} hit={hit} index={index} />)
            )}
          </section>
        </div>
      ) : !error ? (
        <EmptyState
          icon={<IconLayers className="h-5 w-5" />}
          title="Retrieve grounded context"
          description="Enter a question or phrase above. The retrieval agent selects keyword, vector, hybrid or graph automatically; retrieve chunks alone or generate a cited answer when an answer model is configured."
          action={
            <Link href="/ingest" className="btn btn-primary">
              Ingest a document
            </Link>
          }
        />
      ) : null}
    </div>
  );
}

function HitCard({ hit, index }: { hit: SearchHit; index: number }) {
  const trail = headingTrail(hit.heading);
  const pct = Math.max(4, Math.min(100, Math.round(hit.score * 100)));
  return (
    <article className="card overflow-hidden">
      <header className="flex flex-wrap items-center gap-2 border-b border-white/[0.06] px-4 py-3 sm:px-5">
        <span className="flex h-6 min-w-6 items-center justify-center rounded-lg bg-emerald-400/10 px-1.5 font-mono text-[11px] font-semibold text-emerald-300">
          #{index + 1}
        </span>
        <span className="max-w-[14rem] truncate font-mono text-[11px] text-zinc-500" title={hit.chunk_id}>
          {hit.chunk_id}
        </span>
        <div className="ml-auto flex flex-wrap items-center gap-1.5">
          {hit.vector_score > 0 ? (
            <span className="chip font-mono">vec {hit.vector_score.toFixed(2)}</span>
          ) : null}
          {hit.keyword_score > 0 ? (
            <span className="chip font-mono">kw {hit.keyword_score.toFixed(2)}</span>
          ) : null}
          {hit.graph_score ? (
            <span className="chip border-indigo-400/25 bg-indigo-400/10 font-mono text-indigo-200">
              graph {hit.graph_score.toFixed(2)}
            </span>
          ) : null}
          {hit.rerank_score ? (
            <span className="chip border-amber-400/25 bg-amber-400/10 font-mono text-amber-200">
              rerank {hit.rerank_score.toFixed(2)}
            </span>
          ) : null}
          <span className="chip border-emerald-400/20 bg-emerald-400/10 font-mono text-emerald-300">
            {hit.score.toFixed(3)}
          </span>
          <CopyButton text={hit.content} label="Copy" />
        </div>
      </header>

      <div className="flex items-center gap-3 px-4 pt-3 sm:px-5">
        <div className="h-1 flex-1 overflow-hidden rounded-full bg-white/[0.06]">
          <div
            className="h-full rounded-full bg-gradient-to-r from-emerald-400 to-teal-300"
            style={{ width: `${pct}%` }}
          />
        </div>
        <span className="w-20 text-right font-mono text-[10px] text-zinc-500">{pct}% match</span>
      </div>

      {trail ? (
        <div className="mt-3 flex items-center gap-1.5 px-4 text-[11px] text-zinc-400 sm:px-5">
          <IconChevronRight className="h-3 w-3 shrink-0 text-emerald-400/70" />
          <span className="truncate">{trail}</span>
        </div>
      ) : null}

      {hit.matched_entities && hit.matched_entities.length > 0 ? (
        <div className="mt-2 flex flex-wrap items-center gap-1.5 px-4 text-[11px] text-zinc-500 sm:px-5">
          <span>Matched entities:</span>
          {hit.matched_entities.slice(0, 6).map((name) => (
            <span key={name} className="chip border-indigo-400/20 bg-indigo-400/[0.06] text-indigo-200">
              {name}
            </span>
          ))}
        </div>
      ) : null}

      <div className="px-4 py-4 sm:px-5">
        <pre className="max-h-80 overflow-auto whitespace-pre-wrap break-words font-sans text-[13px] leading-relaxed text-zinc-200">
          {hit.content}
        </pre>
      </div>

      <footer className="flex flex-wrap items-center gap-x-3 gap-y-2 border-t border-white/[0.06] px-4 py-2.5 text-[11px] text-zinc-500 sm:px-5">
        <span className="inline-flex min-w-0 items-center gap-1.5 text-zinc-300">
          <IconFile className="h-3.5 w-3.5 shrink-0" />
          <span className="truncate">{baseName(hit.file_path)}</span>
        </span>
        <span className="font-mono">{shortDocID(hit.doc_id)}</span>
        <span className="ml-auto flex flex-wrap items-center gap-2">
          <span>{formatNumber(hit.tokens)} tokens</span>
          <span>· order {hit.order}</span>
          {hit.sidecar ? <span className="chip font-mono text-[10px]">{hit.sidecar.type}</span> : null}
        </span>
      </footer>
    </article>
  );
}
