"use client";

import { useEffect, useMemo, useRef, useState } from "react";
import { createPortal } from "react-dom";
import {
  Background,
  BackgroundVariant,
  Controls,
  Handle,
  Position,
  ReactFlow,
  type Edge,
  type Node,
  type NodeProps,
  type NodeTypes,
  type ReactFlowInstance,
} from "@xyflow/react";
import {
  IconAlert,
  IconMaximize,
  IconMinimize,
  IconPause,
  IconPlay,
  IconTrash,
  IconUpload,
  IconX,
} from "@/components/icons";
import { api, type IngestDetail, type IngestEntry } from "@/lib/api";

type TreeNode = {
  key: string;
  label: string;
  path: string;
  depth: number;
  entry?: IngestEntry;
  children: TreeNode[];
  status: string;
  x: number;
  y: number;
};

type IngestNodeData = {
  label: string;
  sub: string;
  status: string;
  entry?: IngestEntry;
  clickable: boolean;
  root: boolean;
  paused: boolean;
  tooltip: string;
  onDelete?: () => void;
  onPause?: () => void;
};

type IngestFlowNode = Node<IngestNodeData>;

const NODE_W = 250;
const NODE_H = 56;
const GAP_X = 70;
const GAP_Y = 14;
const MARGIN = 24;

const STATUS_STYLE: Record<string, { label: string; stroke: string; fill: string; text: string }> = {
  pending: { label: "Pending", stroke: "#71717a", fill: "rgba(113,113,122,0.12)", text: "#d4d4d8" },
  processing: { label: "Processing", stroke: "#38bdf8", fill: "rgba(56,189,248,0.12)", text: "#bae6fd" },
  parsed: { label: "Parsed", stroke: "#34d399", fill: "rgba(52,211,153,0.12)", text: "#a7f3d0" },
  passed: { label: "Indexed", stroke: "#34d399", fill: "rgba(52,211,153,0.12)", text: "#a7f3d0" },
  failed: { label: "Failed", stroke: "#f87171", fill: "rgba(248,113,113,0.14)", text: "#fecaca" },
  skipped: { label: "Skipped", stroke: "#fbbf24", fill: "rgba(251,191,36,0.12)", text: "#fde68a" },
  paused: { label: "Paused", stroke: "#c084fc", fill: "rgba(192,132,252,0.12)", text: "#e9d5ff" },
  group: { label: "Folder", stroke: "#52525b", fill: "rgba(63,63,70,0.35)", text: "#e4e4e7" },
};

function entrySegments(entry: IngestEntry, batchName: string): string[] {
  let raw = (entry.relative_path || entry.file || "").trim();
  if (raw.startsWith(batchName + "!")) {
    raw = raw.slice(batchName.length + 1);
  }
  if (!raw || raw === batchName) {
    raw = entry.name || raw || entry.file || "file";
  }
  return raw
    .split(/[!/\\]+/)
    .map((part) => part.trim())
    .filter(Boolean);
}

function aggregateStatus(children: TreeNode[]): string {
  // Skipped entries keep their own yellow badge; they must not turn ancestor
  // folders/root yellow.
  const active = children.filter((c) => c.status !== "skipped");
  if (active.length === 0) return "group";
  if (active.some((c) => c.status === "failed")) return "failed";
  if (active.some((c) => c.status === "processing")) return "processing";
  if (active.some((c) => c.status === "pending")) return "pending";
  if (active.some((c) => c.status === "parsed")) return "parsed";
  if (active.every((c) => c.status === "passed")) return "passed";
  return "group";
}

function buildTree(batchName: string, entries: IngestEntry[]): TreeNode {
  const parsed = entries.map((entry) => ({ entry, segments: entrySegments(entry, batchName) }));
  let rootLabel = batchName;
  if (parsed.length > 0) {
    const common = parsed[0].segments[0];
    if (common && parsed.every((p) => p.segments.length > 1 && p.segments[0] === common)) {
      rootLabel = common;
      for (const p of parsed) p.segments = p.segments.slice(1);
    } else if (/\.zip$/i.test(batchName)) {
      rootLabel = batchName.replace(/\.zip$/i, "");
    }
  }
  const root: TreeNode = {
    key: "root",
    label: rootLabel,
    path: "",
    depth: 0,
    children: [],
    status: "group",
    x: 0,
    y: MARGIN,
  };
  for (const { entry, segments } of parsed) {
    let parent = root;
    for (let i = 0; i < segments.length; i++) {
      const segment = segments[i];
      const path = parent.path ? `${parent.path}/${segment}` : segment;
      let child = parent.children.find((c) => c.label === segment);
      if (!child) {
        child = {
          key: `${parent.key}/${segment}`,
          label: segment,
          path,
          depth: parent.depth + 1,
          children: [],
          status: segment.toLowerCase().endsWith(".zip") ? "group" : "pending",
          x: 0,
          y: 0,
        };
        parent.children.push(child);
      }
      parent = child;
      if (i === segments.length - 1) {
        parent.entry = entry;
        if (entry.replacement_path) {
          const base = entry.replacement_path.split(/[\\/]/).pop();
          if (base) parent.label = base;
        }
      }
    }
  }
  const annotate = (node: TreeNode): string => {
    for (const child of node.children) annotate(child);
    if (node.entry) {
      node.status = node.entry.status;
    } else if (node.children.length > 0) {
      node.status = aggregateStatus(node.children);
    }
    return node.status;
  };
  annotate(root);
  let leafIndex = 0;
  const layout = (node: TreeNode) => {
    node.x = MARGIN + node.depth * (NODE_W + GAP_X);
    if (node.children.length === 0) {
      node.y = MARGIN + leafIndex * (NODE_H + GAP_Y);
      leafIndex += 1;
      return;
    }
    for (const child of node.children) layout(child);
    const first = node.children[0].y;
    const last = node.children[node.children.length - 1].y;
    node.y = (first + last) / 2;
  };
  layout(root);
  return root;
}

function toFlow(
  root: TreeNode,
  onDeleteEntry?: (entry: IngestEntry) => void | Promise<void>,
  onPauseEntry?: (entry: IngestEntry) => void | Promise<void>,
): { nodes: IngestFlowNode[]; edges: Edge[] } {
  const nodes: IngestFlowNode[] = [];
  const edges: Edge[] = [];
  const walk = (node: TreeNode) => {
    const entry = node.entry;
    const displayStatus = entry?.paused ? "paused" : node.status;
    const style = STATUS_STYLE[displayStatus] ?? STATUS_STYLE.group;
    const clickable = Boolean(entry && (entry.status === "failed" || entry.doc_id));
    const canPause = Boolean(
      entry &&
        onPauseEntry &&
        (entry.status === "parsed" || entry.status === "pending" || entry.status === "processing"),
    );
    const sub = entry?.paused
      ? "Paused · ready to resume"
      : entry?.status === "passed" && entry.chunks
        ? `Indexed · ${entry.chunks} chunks`
        : entry?.status === "failed"
          ? entry.failed_phase === "chunk"
            ? "Chunk failed · click to update"
            : "Ingest failed · click to replace"
          : entry?.status === "skipped"
            ? "Skipped"
            : node.children.length > 0
              ? `${node.children.length} item${node.children.length === 1 ? "" : "s"}`
              : style.label;
    const tooltip = [
      entry?.file || node.path || node.label,
      entry ? `${style.label}${entry.parser ? ` · parser: ${entry.parser}` : ""}` : "",
      entry?.relative_path ? `relative: ${entry.relative_path}` : "",
      entry?.error ? `error: ${entry.error}` : "",
      entry?.message ? entry.message : "",
    ]
      .filter(Boolean)
      .join("\n");
    nodes.push({
      id: node.key,
      type: "ingest",
      position: { x: node.x, y: node.y },
      data: {
        label: node.label,
        sub,
        status: node.status,
        entry,
        clickable,
        root: node.depth === 0,
        paused: Boolean(entry?.paused),
        tooltip,
        onDelete: entry && onDeleteEntry ? () => void onDeleteEntry(entry) : undefined,
        onPause: canPause && entry && onPauseEntry ? () => void onPauseEntry(entry) : undefined,
      },
      draggable: false,
      selectable: false,
      connectable: false,
    });
    for (const child of node.children) {
      const childStatus = child.entry?.paused ? "paused" : child.status;
      const childStyle = STATUS_STYLE[childStatus] ?? STATUS_STYLE.pending;
      edges.push({
        id: `edge-${node.key}-${child.key}`,
        source: node.key,
        target: child.key,
        type: "default",
        style: {
          stroke: childStyle.stroke,
          strokeOpacity: 0.55,
          strokeWidth: 1.5,
          strokeDasharray: childStatus === "pending" || childStatus === "paused" ? "4 4" : undefined,
        },
        animated: childStatus === "processing",
      });
      walk(child);
    }
  };
  walk(root);
  return { nodes, edges };
}

function IngestNode({ data }: NodeProps<IngestFlowNode>) {
  const style = data.paused ? STATUS_STYLE.paused : (STATUS_STYLE[data.status] ?? STATUS_STYLE.group);
  return (
    <div
      title={data.tooltip}
      className={`relative rounded-xl border px-3 py-2 pr-14 text-left shadow-lg shadow-black/20 ${data.clickable ? "cursor-pointer" : ""}`}
      style={{
        width: NODE_W,
        minHeight: NODE_H,
        background: style.fill,
        borderColor: style.stroke,
        borderWidth: data.root ? 1.8 : 1.4,
        borderStyle: data.paused || data.status === "pending" ? "dashed" : "solid",
      }}
    >
      <Handle type="target" position={Position.Left} style={{ opacity: 0, width: 1, height: 1, border: "none" }} />
      <div className="flex items-start gap-2">
        <span className="mt-1.5 h-2 w-2 shrink-0 rounded-full" style={{ background: style.stroke }} />
        <div className="min-w-0">
          <div className="truncate text-[11.5px] font-semibold" style={{ color: style.text }}>
            {data.label}
          </div>
          <div className="mt-0.5 truncate text-[10px]" style={{ color: style.stroke }}>
            {data.sub}
          </div>
        </div>
      </div>
      <Handle type="source" position={Position.Right} style={{ opacity: 0, width: 1, height: 1, border: "none" }} />
      <div className="absolute right-1.5 top-1.5 flex items-center gap-0.5">
        {data.entry && data.onPause ? (
          <button
            type="button"
            title={data.paused ? "Resume entry" : "Pause entry"}
            aria-label={data.paused ? "Resume entry" : "Pause entry"}
            className={`nodrag rounded-md p-1 transition ${
              data.paused
                ? "text-violet-300 hover:bg-violet-500/15 hover:text-violet-200"
                : "text-zinc-500 hover:bg-violet-500/15 hover:text-violet-300"
            }`}
            onPointerDown={(e) => e.stopPropagation()}
            onMouseDown={(e) => e.stopPropagation()}
            onClick={(e) => {
              e.stopPropagation();
              data.onPause?.();
            }}
          >
            {data.paused ? <IconPlay className="h-3.5 w-3.5" /> : <IconPause className="h-3.5 w-3.5" />}
          </button>
        ) : null}
        {data.entry && data.onDelete ? (
          <button
            type="button"
            title="Delete entry"
            aria-label="Delete entry"
            className="nodrag rounded-md p-1 text-zinc-500 transition hover:bg-rose-500/15 hover:text-rose-300"
            onPointerDown={(e) => e.stopPropagation()}
            onMouseDown={(e) => e.stopPropagation()}
            onClick={(e) => {
              e.stopPropagation();
              data.onDelete?.();
            }}
          >
            <IconTrash className="h-3.5 w-3.5" />
          </button>
        ) : null}
      </div>
    </div>
  );
}

const nodeTypes = { ingest: IngestNode } satisfies NodeTypes;

export function IngestCanvas({
  batchId,
  batchName,
  entries,
  onRefresh,
  onDeleteEntry,
  onPauseEntry,
  compact = false,
}: {
  batchId: string;
  batchName: string;
  entries: IngestEntry[];
  onRefresh?: (detail?: IngestDetail) => void | Promise<void>;
  onDeleteEntry?: (entry: IngestEntry) => void | Promise<void>;
  onPauseEntry?: (entry: IngestEntry) => void | Promise<void>;
  compact?: boolean;
}) {
  const [replacing, setReplacing] = useState<IngestEntry | null>(null);
  const [fullscreen, setFullscreen] = useState(false);
  const flowRef = useRef<ReactFlowInstance<IngestFlowNode, Edge> | null>(null);
  const root = useMemo(() => buildTree(batchName, entries), [batchName, entries]);
  const flow = useMemo(() => toFlow(root, onDeleteEntry, onPauseEntry), [root, onDeleteEntry, onPauseEntry]);

  useEffect(() => {
    if (!fullscreen) return;
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === "Escape") setFullscreen(false);
    };
    const previousOverflow = document.body.style.overflow;
    document.body.style.overflow = "hidden";
    window.addEventListener("keydown", onKeyDown);
    return () => {
      document.body.style.overflow = previousOverflow;
      window.removeEventListener("keydown", onKeyDown);
    };
  }, [fullscreen]);

  useEffect(() => {
    const frame = window.requestAnimationFrame(() => {
      flowRef.current?.fitView({ padding: 0.2 });
    });
    return () => window.cancelAnimationFrame(frame);
  }, [fullscreen]);

  const instructions =
    "Ingest tree · drag to pan · scroll or use controls to zoom · click a failed node to replace · double-click any node to update it";

  const canvas = (isFullscreen: boolean) => (
    <div
      className={
        isFullscreen
          ? "fixed inset-0 z-[60] flex h-dvh w-screen flex-col overflow-hidden bg-zinc-950"
          : "overflow-hidden rounded-xl border border-white/[0.07] bg-zinc-950/50"
      }
    >
      <div
        className={`flex items-center justify-between gap-3 ${
          isFullscreen ? "border-b border-white/[0.07] px-4 py-2.5" : "px-3 pt-2"
        }`}
      >
        <div className="min-w-0 truncate text-[10px] font-semibold uppercase tracking-wider text-zinc-500">
          {instructions}
        </div>
        <button
          type="button"
          className="btn btn-secondary shrink-0 px-2.5 py-1 text-[11px]"
          onClick={() => setFullscreen(!isFullscreen)}
          title={isFullscreen ? "Exit full screen (Esc)" : "Full screen"}
          aria-label={isFullscreen ? "Exit full screen" : "Enter full screen"}
        >
          {isFullscreen ? <IconMinimize className="h-3.5 w-3.5" /> : <IconMaximize className="h-3.5 w-3.5" />}
          {isFullscreen ? "Exit full screen" : "Full screen"}
        </button>
      </div>
      <div
        className={isFullscreen ? "relative min-h-0 flex-1" : undefined}
        style={isFullscreen ? undefined : { width: "100%", height: compact ? 420 : 560 }}
      >
        <ReactFlow
          nodes={flow.nodes}
          edges={flow.edges}
          nodeTypes={nodeTypes}
          fitView
          fitViewOptions={{ padding: 0.2 }}
          minZoom={0.35}
          maxZoom={2}
          nodesDraggable={false}
          nodesConnectable={false}
          elementsSelectable={false}
          proOptions={{ hideAttribution: true }}
          onInit={(instance) => {
            flowRef.current = instance;
          }}
          onNodeClick={(_, node) => {
            const data = node.data as IngestNodeData;
            const entry = data.entry;
            if (!entry) return;
            if (entry.status === "failed" && entry.id) {
              setReplacing(entry);
            }
          }}
          onNodeDoubleClick={(_, node) => {
            const data = node.data as IngestNodeData;
            const entry = data.entry;
            if (entry?.id && entry.status !== "pending" && entry.status !== "processing") {
              setReplacing(entry);
            }
          }}
        >
          <Background variant={BackgroundVariant.Dots} gap={18} size={1} color="#3f3f46" />
          <Controls showInteractive={false} />
        </ReactFlow>
      </div>
    </div>
  );

  return (
    <div>
      {fullscreen ? createPortal(canvas(true), document.body) : canvas(false)}

      {replacing ? (
        <ReplaceEntryDialog
          batchId={batchId}
          entry={replacing}
          onClose={() => setReplacing(null)}
          onReplaced={async (detail) => {
            setReplacing(null);
            await onRefresh?.(detail);
          }}
        />
      ) : null}
    </div>
  );
}

export function ReplaceEntryDialog({
  batchId,
  entry,
  onClose,
  onReplaced,
}: {
  batchId: string;
  entry: IngestEntry;
  onClose: () => void;
  onReplaced: (detail: IngestDetail) => void | Promise<void>;
}) {
  const [file, setFile] = useState<File | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  async function submit() {
    if (!entry.id) {
      setError("This entry has no persistent id; reload the page and try again.");
      return;
    }
    if (!file) {
      setError("Choose a replacement file first.");
      return;
    }
    setBusy(true);
    setError(null);
    try {
      const detail = await api.replaceIngestEntry(batchId, entry.id, file);
      await onReplaced(detail);
    } catch (err) {
      setError(err instanceof Error ? err.message : "Replacement failed");
    } finally {
      setBusy(false);
    }
  }

  if (typeof document === "undefined") return null;

  return createPortal(
    <div className="fixed inset-0 z-[80] flex items-center justify-center p-4" role="dialog" aria-modal="true">
      <button type="button" aria-label="Close replacement dialog" className="absolute inset-0 bg-black/70" onClick={onClose} />
      <div className="relative w-full max-w-lg rounded-2xl border border-white/10 bg-zinc-950 p-5 shadow-2xl">
        <div className="flex items-start justify-between gap-3">
          <div className="min-w-0">
            <p className="text-[10px] font-semibold uppercase tracking-wider text-red-300">
              {entry.status === "failed" ? "Replace failed file" : "Update file"}
            </p>
            <h3 className="mt-1 truncate text-base font-semibold text-zinc-50">{entry.name || entry.file}</h3>
            <p className="mt-0.5 break-all font-mono text-[11px] text-zinc-500">{entry.relative_path || entry.file}</p>
          </div>
          <button type="button" className="btn-ghost rounded-lg p-1.5" onClick={onClose} aria-label="Close">
            <IconX className="h-4 w-4" />
          </button>
        </div>
        {entry.error ? (
          <div className="mt-3 flex items-start gap-2 rounded-xl border border-red-400/20 bg-red-400/[0.06] px-3 py-2 text-xs text-red-200">
            <IconAlert className="mt-0.5 h-3.5 w-3.5 shrink-0" />
            <span className="break-words">{entry.error}</span>
          </div>
        ) : null}
        <div className="mt-4 space-y-3">
          <label className="block text-xs font-medium text-zinc-300" htmlFor="replacement-file">
            Replacement file
          </label>
          <input
            id="replacement-file"
            type="file"
            className="block w-full cursor-pointer rounded-xl border border-white/10 bg-white/[0.03] px-3 py-2 text-sm text-zinc-200 file:mr-3 file:rounded-lg file:border-0 file:bg-emerald-400 file:px-3 file:py-1.5 file:text-xs file:font-semibold file:text-zinc-950"
            onChange={(e) => {
              setFile(e.target.files?.[0] ?? null);
              setError(null);
            }}
          />
          {entry.extracted_path ? (
            <p className="text-[11px] text-zinc-500">
              Will overwrite this entry&apos;s extracted output and update related chunks/vectors for this entry only.
            </p>
          ) : null}
        </div>
        {error ? <p className="mt-3 rounded-xl border border-red-400/20 bg-red-400/[0.06] px-3 py-2 text-xs text-red-200">{error}</p> : null}
        <div className="mt-5 flex justify-end gap-2">
          <button type="button" className="btn btn-secondary" onClick={onClose} disabled={busy}>
            Cancel
          </button>
          <button type="button" className="btn btn-primary" onClick={() => void submit()} disabled={busy || !file}>
            {busy ? (
              <>
                <span className="h-4 w-4 animate-spin rounded-full border-2 border-zinc-950/30 border-t-zinc-950" />
                Replacing…
              </>
            ) : (
              <>
                <IconUpload className="h-4 w-4" />
                {entry.status === "failed" ? "Replace & re-index" : "Update & re-index"}
              </>
            )}
          </button>
        </div>
      </div>
    </div>,
    document.body,
  );
}
