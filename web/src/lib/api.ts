const API_BASE = (process.env.NEXT_PUBLIC_API_BASE ?? "").replace(/\/+$/, "");

export class ApiError extends Error {
  status: number;

  constructor(message: string, status: number) {
    super(message);
    this.name = "ApiError";
    this.status = status;
  }
}

async function request<T>(path: string, init?: RequestInit): Promise<T> {
  const headers = new Headers(init?.headers);
  if (init?.body && !(init.body instanceof FormData) && !headers.has("Content-Type")) {
    headers.set("Content-Type", "application/json");
  }
  let res: Response;
  try {
    res = await fetch(`${API_BASE}${path}`, { ...init, headers, cache: "no-store" });
  } catch {
    throw new ApiError(
      `Cannot reach the goretrieve API${API_BASE ? ` at ${API_BASE}` : ""}. Make sure the Gin server is running (rag serve).`,
      0,
    );
  }
  const text = await res.text();
  let data: unknown = null;
  if (text) {
    try {
      data = JSON.parse(text);
    } catch {
      data = text;
    }
  }
  if (!res.ok) {
    let message = `Request failed with status ${res.status}`;
    if (data && typeof data === "object" && "error" in data) {
      const err = (data as { error?: unknown }).error;
      if (typeof err === "string") message = err;
    } else if (typeof data === "string" && data.trim()) {
      message = data.trim().slice(0, 300);
    }
    throw new ApiError(message, res.status);
  }
  return data as T;
}

export interface ConfigInfo {
  storage_backend: string;
  embedding_provider: string;
  embedding_model: string;
  embedding_dimension: number;
  llm_model: string;
  llm_available: boolean;
  llm_error?: string;
  default_strategy: string;
  chunk_token_size: number;
  chunk_overlap_token_size: number;
  embedding_token_limit: number;
  embedding_batch_size: number;
  default_mode: string;
  default_top_k: number;
  max_top_k: number;
  vector_weight: number;
  keyword_weight: number;
  token_budget: number;
  output_dir: string;
  supported_strategies: string[];
  supported_modes: string[];
  supported_process_options: string[];
}

export interface Stats {
  documents: number;
  processed: number;
  failed: number;
  chunks: number;
  tokens: number;
  storage: string;
  embedding_provider: string;
  embedding_model: string;
  embedding_dimension: number;
  llm_model: string;
  llm_available: boolean;
}

export interface DocumentSummary {
  doc_id: string;
  file_path: string;
  status: string;
  chunks_count: number;
  content_length: number;
  content_summary?: string;
  error_msg?: string;
  chunk_method?: string;
  parse_engine?: string;
  parse_format?: string;
  process_start_time?: number;
  process_end_time?: number;
  hard_fallback_split?: string;
  metadata?: Record<string, unknown>;
}

export interface HeadingRef {
  level: number;
  heading: string;
  parent_headings?: string[];
}

export interface SidecarRef {
  type: string;
  id: string;
  refs?: { type: string; id: string }[];
}

export interface Chunk {
  chunk_id: string;
  tokens: number;
  content: string;
  full_doc_id: string;
  chunk_order_index: number;
  file_path: string;
  sidecar?: SidecarRef;
  heading?: HeadingRef;
  llm_cache_list?: string[];
}

export interface DocumentDetail extends DocumentSummary {
  chunks: Chunk[];
}

export interface IngestResult {
  doc_id: string;
  file_path: string;
  status: string;
  chunks: number;
  tokens: number;
  chunk_method: string;
  chunk_opts?: string;
  mm_chunks?: number;
  parse_engine?: string;
  parse_format?: string;
  sidecar_path?: string;
  duration_ms: number;
}

export interface IngestIssue {
  file: string;
  message: string;
}

export type IngestEntryStatus = "pending" | "processing" | "passed" | "failed" | "skipped";

export interface IngestEntry {
  file: string;
  status: IngestEntryStatus;
  parser?: string;
  doc_id?: string;
  chunks?: number;
  tokens?: number;
  error?: string;
  message?: string;
}

export interface UploadJob {
  job_id: string;
  filename: string;
  status: "pending" | "running" | "completed" | "failed";
  entries: IngestEntry[];
  results?: IngestResult[];
  errors?: IngestIssue[];
  skipped?: IngestIssue[];
  error?: string;
  duration_ms?: number;
}

export interface IngestBatchResult {
  results: IngestResult[];
  errors?: IngestIssue[];
  skipped?: IngestIssue[];
}

export interface IngestTextPayload {
  name?: string;
  content: string;
  doc_id?: string;
  strategy?: string;
  process_options?: string;
  chunk_token_size?: number;
  chunk_overlap_token_size?: number;
}

export interface QueryPayload {
  query: string;
  mode?: string;
  top_k?: number;
  doc_id?: string;
}

export interface SearchHit {
  chunk_id: string;
  doc_id: string;
  file_path: string;
  content: string;
  snippet: string;
  score: number;
  vector_score: number;
  keyword_score: number;
  tokens: number;
  order: number;
  heading?: HeadingRef;
  sidecar?: SidecarRef;
}

export interface RetrieveResult {
  query: string;
  mode: string;
  hits: SearchHit[];
  context: string;
  tokens: number;
  took_ms: number;
  answer?: string;
  model?: string;
  answer_error?: string;
}

export const api = {
  health: () => request<{ status: string; version?: string; uptime_secs?: number }>("/api/health"),
  config: () => request<ConfigInfo>("/api/config"),
  stats: () => request<Stats>("/api/stats"),
  documents: () => request<{ documents: DocumentSummary[]; count: number }>("/api/documents"),
  document: (id: string) => request<DocumentDetail>(`/api/documents/${encodeURIComponent(id)}`),
  deleteDocument: (id: string) =>
    request<{ deleted: string }>(`/api/documents/${encodeURIComponent(id)}`, { method: "DELETE" }),
  ingestText: (payload: IngestTextPayload) =>
    request<IngestResult>("/api/documents/text", {
      method: "POST",
      body: JSON.stringify(payload),
    }),
  ingestFile: (file: File, fields: Record<string, string>) =>
    request<IngestBatchResult>("/api/documents/file", { method: "POST", body: fileForm(file, fields) }),
  uploadFileJob: (file: File, fields: Record<string, string>) =>
    request<UploadJob>("/api/documents/file", {
      method: "POST",
      body: fileForm(file, fields, { async: "1" }),
    }),
  uploadJob: (id: string) => request<UploadJob>(`/api/uploads/${encodeURIComponent(id)}`),
  retrieve: (payload: QueryPayload) =>
    request<RetrieveResult>("/api/retrieve", {
      method: "POST",
      body: JSON.stringify(payload),
    }),
  answer: (payload: QueryPayload) =>
    request<RetrieveResult>("/api/answer", {
      method: "POST",
      body: JSON.stringify(payload),
    }),
};

function fileForm(file: File, fields: Record<string, string>, extra?: Record<string, string>): FormData {
  const form = new FormData();
  form.append("file", file);
  for (const [key, value] of Object.entries({ ...fields, ...extra })) {
    if (value !== undefined && value !== null && String(value).trim() !== "") {
      form.append(key, String(value));
    }
  }
  return form;
}
