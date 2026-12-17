export function formatNumber(n: number | undefined | null): string {
  if (n === undefined || n === null || Number.isNaN(n)) return "0";
  return new Intl.NumberFormat("en-US").format(n);
}

export function formatTimestamp(unixSeconds?: number): string {
  if (!unixSeconds) return "—";
  const d = new Date(unixSeconds * 1000);
  if (Number.isNaN(d.getTime())) return "—";
  return new Intl.DateTimeFormat("en-US", {
    month: "short",
    day: "numeric",
    year: "numeric",
    hour: "2-digit",
    minute: "2-digit",
  }).format(d);
}

export function formatDuration(ms?: number): string {
  if (ms === undefined || ms === null) return "—";
  if (ms < 1000) return `${Math.round(ms)} ms`;
  if (ms < 60_000) return `${(ms / 1000).toFixed(2)} s`;
  const mins = Math.floor(ms / 60_000);
  const secs = Math.round((ms % 60_000) / 1000);
  return `${mins}m ${secs}s`;
}

export function formatChars(n?: number): string {
  if (!n) return "0 chars";
  if (n < 1000) return `${n} chars`;
  if (n < 1_000_000) return `${(n / 1000).toFixed(1)}k chars`;
  return `${(n / 1_000_000).toFixed(1)}M chars`;
}

export function formatBytes(bytes?: number): string {
  if (!bytes) return "0 B";
  if (bytes < 1024) return `${bytes} B`;
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`;
  return `${(bytes / (1024 * 1024)).toFixed(1)} MB`;
}

export function fileExtension(path: string): string {
  const name = path.split(/[\\/]/).pop() ?? path;
  const idx = name.lastIndexOf(".");
  if (idx <= 0 || idx === name.length - 1) return "txt";
  return name.slice(idx + 1).toLowerCase();
}

export function baseName(path: string): string {
  const parts = path.split(/[\\/]/);
  return parts[parts.length - 1] || path;
}

export function shortDocID(id: string): string {
  if (id.length <= 14) return id;
  return `${id.slice(0, 10)}…${id.slice(-4)}`;
}

export function headingTrail(heading?: { heading: string; parent_headings?: string[] }): string {
  if (!heading) return "";
  const parts = [...(heading.parent_headings ?? []), heading.heading].filter(Boolean);
  return parts.join(" › ");
}

export function statusTone(status: string): string {
  switch (status) {
    case "processed":
      return "border-emerald-400/25 bg-emerald-400/10 text-emerald-300";
    case "failed":
      return "border-rose-400/25 bg-rose-400/10 text-rose-300";
    case "processing":
    case "parsing":
    case "analyzing":
      return "border-sky-400/25 bg-sky-400/10 text-sky-300";
    default:
      return "border-amber-400/25 bg-amber-400/10 text-amber-300";
  }
}

export function chunkMethodLabel(method?: string): string {
  switch (method) {
    case "fixed_token":
      return "Fixed token";
    case "recursive_character":
      return "Recursive character";
    case "semantic_vector":
      return "Semantic vector";
    case "paragraph_semantic":
      return "Paragraph semantic";
    case "custom_chunking_func":
      return "Custom";
    case "custom_chunking_func_fallback":
    case "legacy_chunking_func":
      return "Legacy / fallback";
    default:
      return method || "—";
  }
}
