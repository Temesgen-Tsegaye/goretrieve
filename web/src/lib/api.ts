import { getActiveProjectId } from "@/lib/project";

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
  if (!headers.has("X-Project-ID")) {
    const projectId = getActiveProjectId();
    if (projectId) headers.set("X-Project-ID", projectId);
  }
  let res: Response;
  try {
    res = await fetch(`${API_BASE}${path}`, { ...init, headers, cache: "no-store" });
  } catch {
    throw new ApiError(
      `Cannot reach the goretrieve API${API_BASE ? ` at ${API_BASE}` : ""}. Make sure the API server is running (go run ./cmd/server).`,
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
  graph_enabled: boolean;
  graph_backend: string;
  graph_extraction: string;
  embedding_provider: string;
  embedding_model: string;
  embedding_dimension: number;
  llm_model: string;
  llm_role_models?: Record<string, string>;
  llm_available: boolean;
  llm_error?: string;
  llm_cache_enabled?: boolean;
  rerank_enabled?: boolean;
  rerank_model?: string;
  multimodal_enabled?: boolean;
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
  originals_dir: string;
  supported_strategies: string[];
  supported_modes: string[];
  supported_process_options: string[];
}

export interface Stats {
  project_id?: string;
  documents: number;
  chunks: number;
  entities: number;
  relations: number;
  tokens: number;
  storage: string;
  embedding_provider: string;
  embedding_model: string;
  embedding_dimension: number;
  llm_model: string;
  llm_available: boolean;
}

export interface IngestResult {
  project_id?: string;
  doc_id: string;
  file_path: string;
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
  phase?: "parse" | "chunk";
}

export type IngestEntryStatus = "pending" | "processing" | "parsed" | "passed" | "failed" | "skipped";

export interface IngestEntry {
  id?: string;
  parent_id?: string;
  file: string;
  name?: string;
  relative_path?: string;
  kind?: string;
  depth?: number;
  status: IngestEntryStatus;
  parser?: string;
  doc_id?: string;
  chunks?: number;
  tokens?: number;
  error?: string;
  message?: string;
  storage_path?: string;
  extracted_path?: string;
  replacement_path?: string;
  size_bytes?: number;
  failed_phase?: string;
  paused?: boolean;
  metadata?: Record<string, unknown>;
  created_at?: number;
  updated_at?: number;
}

export interface UploadJob {
  job_id: string;
  project_id?: string;
  filename: string;
  kind?: string;
  original_path?: string;
  phase?: "parse" | "chunk";
  status: "pending" | "running" | "parsed" | "completed" | "failed";
  entries: IngestEntry[];
  results?: IngestResult[];
  errors?: IngestIssue[];
  parse_errors?: IngestIssue[];
  chunk_errors?: IngestIssue[];
  skipped?: IngestIssue[];
  error?: string;
  duration_ms?: number;
  created_at?: number;
  updated_at?: number;
}

export interface IngestBatch {
  id: string;
  project_id?: string;
  name: string;
  filename?: string;
  kind: string;
  original_path?: string;
  content_hash?: string;
  size_bytes?: number;
  phase: string;
  status: string;
  error?: string;
  strategy?: string;
  process_options?: string;
  chunk_token_size?: number;
  chunk_overlap_token_size?: number;
  chunk_options?: Record<string, unknown>;
  total_entries: number;
  parsed_entries: number;
  chunked_entries: number;
  failed_entries: number;
  parse_failed_entries: number;
  chunk_failed_entries: number;
  paused_entries: number;
  skipped_entries: number;
  created_at: number;
  updated_at: number;
  started_at?: number;
  finished_at?: number;
  duration_ms?: number;
}

export interface IngestEvent {
  id: string;
  batch_id: string;
  entry_id?: string;
  stage: string;
  status?: string;
  message?: string;
  created_at: number;
}

export interface IngestDetail extends IngestBatch {
  entries: IngestEntry[];
  events?: IngestEvent[];
}

export interface ChunkUploadPayload {
  strategy?: string;
  process_options?: string;
  chunk_token_size?: number;
  chunk_overlap_token_size?: number;
  chunk_options?: Record<string, unknown>;
}

export interface IngestBatchResult {
  results: IngestResult[];
  errors?: IngestIssue[];
  skipped?: IngestIssue[];
}

export interface GraphEntity {
  name: string;
  entity_type?: string;
  description?: string;
  source_ids?: string[];
  file_paths?: string[];
}

export interface GraphRelation {
  source: string;
  target: string;
  description?: string;
  keywords?: string[];
  weight?: number;
  source_ids?: string[];
  file_paths?: string[];
}

export interface IngestTextPayload {
  project_id?: string;
  name?: string;
  content: string;
  doc_id?: string;
  strategy?: string;
  process_options?: string;
  chunk_token_size?: number;
  chunk_overlap_token_size?: number;
}

export interface QueryPayload {
  project_id?: string;
  query: string;
  mode?: string;
  top_k?: number;
  doc_id?: string;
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

export interface SearchHit {
  chunk_id: string;
  doc_id: string;
  file_path: string;
  content: string;
  snippet: string;
  score: number;
  vector_score: number;
  keyword_score: number;
  graph_score?: number;
  rerank_score?: number;
  matched_entities?: string[];
  tokens: number;
  order: number;
  heading?: HeadingRef;
  sidecar?: SidecarRef;
}

export interface GraphContextEntity {
  name: string;
  entity_type?: string;
  description?: string;
  source_ids?: string[];
  file_paths?: string[];
}

export interface GraphContextRelation {
  source: string;
  target: string;
  description?: string;
  keywords?: string[];
  weight?: number;
  source_ids?: string[];
  file_paths?: string[];
}

export interface GraphContext {
  entities: GraphContextEntity[];
  relations: GraphContextRelation[];
}

export interface QueryKeywords {
  low_level?: string[];
  high_level?: string[];
}

export interface SummaryHit {
  summary_id: string;
  kind: "community" | "tree" | string;
  level: number;
  title: string;
  summary: string;
  score: number;
  source_ids?: string[];
  file_paths?: string[];
}

export interface CompilationMeta {
  project_id?: string;
  compiled_at: number;
  chunk_count: number;
  document_count: number;
  entity_count: number;
  relation_count: number;
  community_count: number;
  tree_node_count: number;
  tree_levels: number;
  fingerprint: string;
  llm_used: boolean;
}

export interface CompilationResult {
  meta: CompilationMeta;
  communities: SummaryHit[];
  tree: SummaryHit[];
}

export interface RetrieveResult {
  query: string;
  mode: string;
  requested_mode?: string;
  mode_reason?: string;
  hits: SearchHit[];
  graph_context?: GraphContext;
  summaries?: SummaryHit[];
  query_keywords?: QueryKeywords;
  context: string;
  tokens: number;
  took_ms: number;
  answer?: string;
  model?: string;
  answer_error?: string;
}

export interface Project {
  id: string;
  name: string;
  description?: string;
  created_at: number;
  updated_at: number;
}

export interface ProjectListResponse {
  projects: Project[];
  count: number;
  default_project_id: string;
}

export interface CreateProjectInput {
  id?: string;
  name: string;
  description?: string;
}

export interface UpdateProjectInput {
  name?: string;
  description?: string;
}

export interface RoutingConfig {
  default: string;
  routing: Record<string, string>;
  rules: string[];
  fallback: { enabled: boolean };
}

export interface ParserEngineInfo {
  name: string;
  extensions: string[];
  available: boolean;
  error?: string;
}

export interface ParserRoutingResponse {
  config: RoutingConfig;
  engines: ParserEngineInfo[];
}

export const api = {
  health: () => request<{ status: string; version?: string; uptime_secs?: number }>("/api/health"),
  projects: () => request<ProjectListResponse>("/api/projects"),
  createProject: (input: CreateProjectInput) =>
    request<Project>("/api/projects", { method: "POST", body: JSON.stringify(input) }),
  project: (id: string) => request<Project>(`/api/projects/${encodeURIComponent(id)}`),
  updateProject: (id: string, input: UpdateProjectInput) =>
    request<Project>(`/api/projects/${encodeURIComponent(id)}`, { method: "PUT", body: JSON.stringify(input) }),
  deleteProject: (id: string) =>
    request<{ deleted: string }>(`/api/projects/${encodeURIComponent(id)}`, { method: "DELETE" }),
  config: () => request<ConfigInfo>("/api/config"),
  stats: () => request<Stats>("/api/stats"),
  graph: () => request<{ project_id: string; entities: GraphEntity[]; relations: GraphRelation[] }>("/api/graph"),
  parserRouting: () => request<ParserRoutingResponse>("/api/parser/routing"),
  updateParserRouting: (config: RoutingConfig) =>
    request<ParserRoutingResponse>("/api/parser/routing", {
      method: "PUT",
      body: JSON.stringify(config),
    }),
  resetParserRouting: () => request<ParserRoutingResponse>("/api/parser/routing", { method: "DELETE" }),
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
  chunkUploadJob: (id: string, payload: ChunkUploadPayload) =>
    request<UploadJob>(`/api/uploads/${encodeURIComponent(id)}/chunk`, {
      method: "POST",
      body: JSON.stringify(payload),
    }),
  ingests: () => request<{ ingests: IngestBatch[]; count: number }>("/api/ingests"),
  ingest: (id: string) => request<IngestDetail>(`/api/ingests/${encodeURIComponent(id)}`),
  deleteIngest: (id: string) =>
    request<{ deleted: string }>(`/api/ingests/${encodeURIComponent(id)}`, { method: "DELETE" }),
  deleteIngestEntry: (batchId: string, entryId: string) =>
    request<{ deleted: string; batch_deleted?: boolean; detail?: IngestDetail }>(
      `/api/ingests/${encodeURIComponent(batchId)}/entries/${encodeURIComponent(entryId)}`,
      { method: "DELETE" },
    ),
  pauseIngestEntry: (batchId: string, entryId: string) =>
    request<UploadJob>(
      `/api/ingests/${encodeURIComponent(batchId)}/entries/${encodeURIComponent(entryId)}/pause`,
      { method: "POST" },
    ),
  resumeIngestEntry: (batchId: string, entryId: string) =>
    request<UploadJob>(
      `/api/ingests/${encodeURIComponent(batchId)}/entries/${encodeURIComponent(entryId)}/resume`,
      { method: "POST" },
    ),
  chunkIngest: (id: string, payload: ChunkUploadPayload) =>
    request<unknown>(`/api/ingests/${encodeURIComponent(id)}/chunk`, {
      method: "POST",
      body: JSON.stringify(payload),
    }),
  replaceIngestEntry: (batchId: string, entryId: string, file: File) => {
    const form = new FormData();
    form.append("file", file);
    return request<IngestDetail>(
      `/api/ingests/${encodeURIComponent(batchId)}/entries/${encodeURIComponent(entryId)}/replace`,
      { method: "POST", body: form },
    );
  },
  downloadIngestEntry: async (batchId: string, entryId: string): Promise<Blob> => {
    const headers = new Headers();
    const projectId = getActiveProjectId();
    if (projectId) headers.set("X-Project-ID", projectId);
    const res = await fetch(
      `${API_BASE}/api/ingests/${encodeURIComponent(batchId)}/entries/${encodeURIComponent(entryId)}/download`,
      { headers, cache: "no-store" },
    );
    if (!res.ok) {
      let message = `Download failed with status ${res.status}`;
      try {
        const data = (await res.json()) as { error?: string };
        if (data?.error) message = data.error;
      } catch {
        // ignore non-JSON error body
      }
      throw new ApiError(message, res.status);
    }
    return res.blob();
  },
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
  streamAnswer: streamAnswer,
};

export interface StreamAnswerHandlers {
  onMeta?: (result: RetrieveResult) => void;
  onDelta?: (text: string) => void;
  onDone?: (answer: { answer: string; model?: string }) => void;
}

async function streamAnswer(payload: QueryPayload, handlers: StreamAnswerHandlers): Promise<void> {
  const headers = new Headers();
  headers.set("Content-Type", "application/json");
  const projectId = getActiveProjectId();
  if (projectId) headers.set("X-Project-ID", projectId);
  let res: Response;
  try {
    res = await fetch(`${API_BASE}/api/answer/stream`, {
      method: "POST",
      headers,
      body: JSON.stringify(payload),
      cache: "no-store",
    });
  } catch {
    throw new ApiError(
      `Cannot reach the goretrieve API${API_BASE ? ` at ${API_BASE}` : ""}. Make sure the API server is running (go run ./cmd/server).`,
      0,
    );
  }
  if (!res.ok) {
    const text = await res.text();
    let message = `Request failed with status ${res.status}`;
    try {
      const data = JSON.parse(text) as { error?: string };
      if (data?.error) message = data.error;
    } catch {
      if (text.trim()) message = text.trim().slice(0, 300);
    }
    throw new ApiError(message, res.status);
  }
  if (!res.body) {
    throw new ApiError("Streaming answer is not supported by this server", 0);
  }
  const reader = res.body.getReader();
  const decoder = new TextDecoder();
  let buffer = "";
  let streamError: string | null = null;
  let done = false;

  const dispatch = (block: string) => {
    if (!block.trim()) return;
    let event = "message";
    const dataLines: string[] = [];
    for (const rawLine of block.split("\n")) {
      const line = rawLine.trimEnd();
      if (line.startsWith("event:")) {
        event = line.slice(6).trim();
      } else if (line.startsWith("data:")) {
        dataLines.push(line.slice(5).trim());
      }
    }
    if (dataLines.length === 0) return;
    let data: unknown;
    try {
      data = JSON.parse(dataLines.join("\n"));
    } catch {
      return;
    }
    if (event === "meta") {
      handlers.onMeta?.(data as RetrieveResult);
    } else if (event === "delta") {
      handlers.onDelta?.((data as { text?: string }).text ?? "");
    } else if (event === "done") {
      const payloadObj = data as { answer?: string; model?: string };
      handlers.onDone?.({ answer: payloadObj.answer ?? "", model: payloadObj.model });
      done = true;
    } else if (event === "error") {
      streamError = (data as { error?: string }).error ?? "Answer stream failed";
    }
  };

  try {
    while (!done) {
      const { value, done: readerDone } = await reader.read();
      if (readerDone) break;
      buffer += decoder.decode(value, { stream: true }).replace(/\r\n/g, "\n");
      let sep = buffer.indexOf("\n\n");
      while (sep >= 0) {
        const block = buffer.slice(0, sep);
        buffer = buffer.slice(sep + 2);
        dispatch(block);
        if (done || streamError) break;
        sep = buffer.indexOf("\n\n");
      }
      if (streamError) break;
    }
    if (!done && buffer.trim()) dispatch(buffer.replace(/\r\n/g, "\n"));
  } finally {
    try {
      await reader.cancel();
    } catch {
      // stream already closed
    }
  }
  if (streamError) {
    throw new ApiError(streamError, 500);
  }
}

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
