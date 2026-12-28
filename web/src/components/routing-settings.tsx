"use client";

import { useCallback, useEffect, useState } from "react";
import { IconRefresh, IconShield, IconX } from "@/components/icons";
import { useProject } from "@/components/project-provider";
import { ErrorBanner, PageHeader, Skeleton } from "@/components/ui";
import { api, type ParserEngineInfo, type RoutingConfig } from "@/lib/api";

const ENGINE_NOTES: Record<string, string> = {
  internal: "Internal in-process parser: streaming Markdown/HTML/CSV/text plus the pure-Go docling library for Office, PDF and EPUB.",
  docling: "External Docling Serve HTTP endpoint from rag.yaml (localhost container or shared remote service).",
};

function engineLabel(name: string): string {
  if (name === "internal") return "Internal";
  if (name === "docling") return "Docling";
  return name;
}

interface RouteRow {
  ext: string;
  engine: string;
}

interface RuleRow {
  pattern: string;
  engine: string;
}

function toRows(config: RoutingConfig): { routes: RouteRow[]; rules: RuleRow[] } {
  const routes = Object.entries(config.routing ?? {})
    .sort(([a], [b]) => a.localeCompare(b))
    .map(([ext, engine]) => ({ ext, engine }));
  const rules = (config.rules ?? []).map((rule) => {
    const idx = rule.indexOf(":");
    if (idx < 0) return { pattern: rule, engine: "" };
    return { pattern: rule.slice(0, idx), engine: rule.slice(idx + 1) };
  });
  return { routes, rules };
}

export function RoutingSettings() {
  const { activeProjectId, activeProject } = useProject();
  const [loading, setLoading] = useState(true);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);
  const [engines, setEngines] = useState<ParserEngineInfo[]>([]);
  const [defaultEngine, setDefaultEngine] = useState("internal");
  const [fallback, setFallback] = useState(false);
  const [routes, setRoutes] = useState<RouteRow[]>([]);
  const [rules, setRules] = useState<RuleRow[]>([]);

  const applyResponse = useCallback((res: { config: RoutingConfig; engines: ParserEngineInfo[] }) => {
    setEngines(res.engines ?? []);
    setDefaultEngine(res.config.default);
    setFallback(Boolean(res.config.fallback?.enabled));
    const rows = toRows(res.config);
    setRoutes(rows.routes);
    setRules(rows.rules);
  }, []);

  const load = useCallback(async () => {
    setLoading(true);
    setError(null);
    try {
      applyResponse(await api.parserRouting());
    } catch (err) {
      setError(err instanceof Error ? err.message : "Failed to load parser routing");
    } finally {
      setLoading(false);
    }
  }, [applyResponse]);

  useEffect(() => {
    void load();
  }, [load]);

  const engineNames = engines.map((e) => e.name);

  function validate(): string | null {
    const seen = new Set<string>();
    for (const row of routes) {
      const ext = row.ext.trim().toLowerCase();
      if (!ext) return "Extension routing has an empty extension.";
      if (!ext.startsWith(".")) return `Route "${ext}" must start with a dot (for example .pdf).`;
      if (seen.has(ext)) return `Duplicate extension route for ${ext}.`;
      seen.add(ext);
      if (!row.engine.trim()) return `Choose an engine for ${ext}.`;
    }
    for (const [i, row] of rules.entries()) {
      if (!row.pattern.trim()) return `Rule ${i + 1} has an empty pattern.`;
      if (row.pattern.includes(":")) return `Rule ${i + 1} pattern must not contain a colon.`;
      if (!row.engine.trim()) return `Rule ${i + 1} needs an engine.`;
    }
    return null;
  }

  function buildConfig(): RoutingConfig {
    const routing: Record<string, string> = {};
    for (const row of routes) {
      routing[row.ext.trim().toLowerCase()] = row.engine.trim().toLowerCase();
    }
    return {
      default: defaultEngine,
      routing,
      rules: rules.map((row) => `${row.pattern.trim().toLowerCase()}:${row.engine.trim().toLowerCase()}`),
      fallback: { enabled: fallback },
    };
  }

  async function save() {
    const problem = validate();
    if (problem) {
      setError(problem);
      setNotice(null);
      return;
    }
    setSaving(true);
    setError(null);
    setNotice(null);
    try {
      const res = await api.updateParserRouting(buildConfig());
      applyResponse(res);
      setNotice("Parser routing saved to the configuration store.");
    } catch (err) {
      setError(err instanceof Error ? err.message : "Failed to save parser routing");
    } finally {
      setSaving(false);
    }
  }

  async function reset() {
    setSaving(true);
    setError(null);
    setNotice(null);
    try {
      const res = await api.resetParserRouting();
      applyResponse(res);
      setNotice("Database override removed; routing restored from rag.yaml.");
    } catch (err) {
      setError(err instanceof Error ? err.message : "Failed to reset parser routing");
    } finally {
      setSaving(false);
    }
  }

  function updateRoute(index: number, patch: Partial<RouteRow>) {
    setRoutes((rows) => rows.map((row, i) => (i === index ? { ...row, ...patch } : row)));
  }

  function updateRule(index: number, patch: Partial<RuleRow>) {
    setRules((rows) => rows.map((row, i) => (i === index ? { ...row, ...patch } : row)));
  }

  function moveRule(index: number, delta: number) {
    setRules((rows) => {
      const target = index + delta;
      if (target < 0 || target >= rows.length) return rows;
      const next = [...rows];
      [next[index], next[target]] = [next[target], next[index]];
      return next;
    });
  }

  return (
    <div className="space-y-8">
      <PageHeader
        eyebrow="Configuration"
        title="Parser routing"
        description={`Project ${activeProject?.name ?? activeProjectId} (${activeProjectId}) · extension routes, ordered glob rules and fallback are stored in the configured KV database and can be edited here or with \`rag routing --project ${activeProjectId}\`.`}
        actions={
          <>
            <button type="button" className="btn btn-secondary" onClick={() => void load()} disabled={loading || saving}>
              <IconRefresh className={`h-4 w-4 ${loading ? "animate-spin" : ""}`} />
              Reload
            </button>
            <button type="button" className="btn btn-secondary" onClick={() => void reset()} disabled={saving || loading}>
              Reset to rag.yaml
            </button>
            <button type="button" className="btn btn-primary" onClick={() => void save()} disabled={saving || loading}>
              <IconShield className="h-4 w-4" />
              {saving ? "Saving…" : "Save routing"}
            </button>
          </>
        }
      />

      {error ? <ErrorBanner message={error} /> : null}
      {notice ? (
        <div className="rounded-2xl border border-emerald-400/25 bg-emerald-400/10 px-4 py-3.5 text-sm text-emerald-100">
          {notice}
        </div>
      ) : null}

      {loading ? (
        <div className="space-y-4">
          <Skeleton className="h-40 w-full" />
          <Skeleton className="h-56 w-full" />
        </div>
      ) : (
        <div className="grid gap-6 xl:grid-cols-[1fr_320px]">
          <div className="space-y-6">
            <section className="card p-5 sm:p-6">
              <h2 className="text-sm font-semibold text-zinc-100">Defaults</h2>
              <p className="mt-1 text-xs text-zinc-500">Used when no rule or extension route matches.</p>
              <div className="mt-4 grid gap-4 sm:grid-cols-2">
                <div>
                  <label className="label" htmlFor="routing-default">
                    Default parser
                  </label>
                  <select
                    id="routing-default"
                    className="field"
                    value={defaultEngine}
                    onChange={(e) => setDefaultEngine(e.target.value)}
                  >
                    {engineNames.map((name) => (
                      <option key={name} value={name}>
                        {engineLabel(name)}
                      </option>
                    ))}
                  </select>
                </div>
                <label className="flex cursor-pointer items-start gap-3 rounded-xl border border-white/10 bg-white/[0.02] p-3.5">
                  <input
                    type="checkbox"
                    className="mt-0.5 h-4 w-4 accent-emerald-400"
                    checked={fallback}
                    onChange={(e) => setFallback(e.target.checked)}
                  />
                  <span>
                    <span className="block text-sm font-medium text-zinc-100">Enable fallback routing</span>
                    <span className="mt-0.5 block text-xs leading-relaxed text-zinc-500">
                      When the preferred engine is unsupported or unavailable, continue through the remaining
                      candidates instead of failing.
                    </span>
                  </span>
                </label>
              </div>
            </section>

            <section className="card overflow-hidden">
              <div className="flex items-center justify-between border-b border-white/[0.06] px-5 py-4 sm:px-6">
                <div>
                  <h2 className="text-sm font-semibold text-zinc-100">Extension routing</h2>
                  <p className="mt-0.5 text-xs text-zinc-500">Exact extension → engine mapping.</p>
                </div>
                <button
                  type="button"
                  className="btn btn-secondary"
                  onClick={() => setRoutes((rows) => [...rows, { ext: ".", engine: defaultEngine }])}
                >
                  Add route
                </button>
              </div>
              {routes.length === 0 ? (
                <p className="px-5 py-6 text-sm text-zinc-500 sm:px-6">No extension routes configured.</p>
              ) : (
                <div className="divide-y divide-white/[0.05]">
                  {routes.map((row, index) => (
                    <div key={index} className="flex flex-col gap-2 px-5 py-3 sm:flex-row sm:items-center sm:px-6">
                      <input
                        className="field font-mono text-xs sm:w-44"
                        value={row.ext}
                        placeholder=".pdf"
                        aria-label="Extension"
                        onChange={(e) => updateRoute(index, { ext: e.target.value })}
                      />
                      <span className="hidden text-zinc-600 sm:block">→</span>
                      <select
                        className="field sm:flex-1"
                        value={row.engine}
                        aria-label={`Engine for ${row.ext}`}
                        onChange={(e) => updateRoute(index, { engine: e.target.value })}
                      >
                        {!engineNames.includes(row.engine) && row.engine ? (
                          <option value={row.engine}>{engineLabel(row.engine)}</option>
                        ) : null}
                        {engineNames.map((name) => (
                          <option key={name} value={name}>
                            {engineLabel(name)}
                          </option>
                        ))}
                      </select>
                      <button
                        type="button"
                        className="btn-ghost self-end rounded-lg p-2 text-zinc-400 hover:text-rose-300 sm:self-auto"
                        aria-label={`Remove route ${row.ext}`}
                        onClick={() => setRoutes((rows) => rows.filter((_, i) => i !== index))}
                      >
                        <IconX className="h-4 w-4" />
                      </button>
                    </div>
                  ))}
                </div>
              )}
            </section>

            <section className="card overflow-hidden">
              <div className="flex items-center justify-between border-b border-white/[0.06] px-5 py-4 sm:px-6">
                <div>
                  <h2 className="text-sm font-semibold text-zinc-100">Ordered glob rules</h2>
                  <p className="mt-0.5 text-xs text-zinc-500">
                    First matching pattern on the extension (without the dot) wins. Use <code>*</code> or patterns like{" "}
                    <code className="font-mono">doc*</code>.
                  </p>
                </div>
                <button
                  type="button"
                  className="btn btn-secondary"
                  onClick={() => setRules((rows) => [...rows, { pattern: "*", engine: defaultEngine }])}
                >
                  Add rule
                </button>
              </div>
              {rules.length === 0 ? (
                <p className="px-5 py-6 text-sm text-zinc-500 sm:px-6">No glob rules configured.</p>
              ) : (
                <div className="divide-y divide-white/[0.05]">
                  {rules.map((row, index) => (
                    <div key={index} className="flex flex-col gap-2 px-5 py-3 sm:flex-row sm:items-center sm:px-6">
                      <span className="w-6 shrink-0 font-mono text-xs text-zinc-500">{index + 1}.</span>
                      <input
                        className="field font-mono text-xs sm:w-48"
                        value={row.pattern}
                        placeholder="doc*"
                        aria-label={`Rule ${index + 1} pattern`}
                        onChange={(e) => updateRule(index, { pattern: e.target.value })}
                      />
                      <span className="hidden text-zinc-600 sm:block">→</span>
                      <select
                        className="field sm:flex-1"
                        value={row.engine}
                        aria-label={`Rule ${index + 1} engine`}
                        onChange={(e) => updateRule(index, { engine: e.target.value })}
                      >
                        {!engineNames.includes(row.engine) && row.engine ? (
                          <option value={row.engine}>{engineLabel(row.engine)}</option>
                        ) : null}
                        {engineNames.map((name) => (
                          <option key={name} value={name}>
                            {engineLabel(name)}
                          </option>
                        ))}
                      </select>
                      <div className="flex items-center gap-1 self-end sm:self-auto">
                        <button
                          type="button"
                          className="btn-ghost rounded-lg px-2 py-1 text-xs text-zinc-400 hover:text-zinc-100 disabled:opacity-30"
                          onClick={() => moveRule(index, -1)}
                          disabled={index === 0}
                          aria-label="Move rule up"
                        >
                          ↑
                        </button>
                        <button
                          type="button"
                          className="btn-ghost rounded-lg px-2 py-1 text-xs text-zinc-400 hover:text-zinc-100 disabled:opacity-30"
                          onClick={() => moveRule(index, 1)}
                          disabled={index === rules.length - 1}
                          aria-label="Move rule down"
                        >
                          ↓
                        </button>
                        <button
                          type="button"
                          className="btn-ghost rounded-lg p-2 text-zinc-400 hover:text-rose-300"
                          aria-label={`Remove rule ${index + 1}`}
                          onClick={() => setRules((rows) => rows.filter((_, i) => i !== index))}
                        >
                          <IconX className="h-4 w-4" />
                        </button>
                      </div>
                    </div>
                  ))}
                </div>
              )}
            </section>
          </div>

          <aside className="space-y-6">
            <section className="card overflow-hidden">
              <div className="border-b border-white/[0.06] px-5 py-4">
                <h2 className="text-sm font-semibold text-zinc-100">Registered engines</h2>
                <p className="mt-0.5 text-xs text-zinc-500">Availability is checked from the live registry.</p>
              </div>
              <ul className="divide-y divide-white/[0.05]">
                {engines.map((engine) => (
                  <li key={engine.name} className="px-5 py-3.5">
                    <div className="flex items-center justify-between gap-2">
                      <span className="font-mono text-xs font-semibold text-zinc-100">{engineLabel(engine.name)}</span>
                      <span
                        className={`inline-flex items-center gap-1.5 text-[11px] font-medium ${
                          engine.available ? "text-emerald-300" : "text-amber-300"
                        }`}
                      >
                        <span className={`h-1.5 w-1.5 rounded-full ${engine.available ? "bg-emerald-400" : "bg-amber-400"}`} />
                        {engine.available ? "Available" : "Unavailable"}
                      </span>
                    </div>
                    {ENGINE_NOTES[engine.name] ? (
                      <p className="mt-1 text-[11px] leading-relaxed text-zinc-400">{ENGINE_NOTES[engine.name]}</p>
                    ) : null}
                    {engine.error ? <p className="mt-1 text-[11px] leading-relaxed text-amber-200/80">{engine.error}</p> : null}
                    <p className="mt-1.5 break-words font-mono text-[10px] leading-relaxed text-zinc-500">
                      {engine.extensions.join(", ") || "no extensions"}
                    </p>
                  </li>
                ))}
              </ul>
            </section>
            <section className="card p-5">
              <h2 className="text-sm font-semibold text-zinc-100">Where this is stored</h2>
              <p className="mt-2 text-xs leading-relaxed text-zinc-400">
                The server keeps this configuration in its project-scoped KV store
                (<code className="font-mono">project:{activeProjectId}:config/parser_routing</code>, or the unprefixed
                default namespace for the default project). With{" "}
                <code className="font-mono">storage.backend=postgres</code> it persists across restarts and is shared with
                the CLI. With the in-memory backend it resets when the server stops.
              </p>
            </section>
          </aside>
        </div>
      )}
    </div>
  );
}
