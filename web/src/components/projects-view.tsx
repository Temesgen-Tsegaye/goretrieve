"use client";

import { useEffect, useState, type FormEvent } from "react";
import { IconCheck, IconDatabase, IconRefresh, IconTrash } from "@/components/icons";
import { useProject } from "@/components/project-provider";
import { ConfirmDialog } from "@/components/confirm-dialog";
import { ErrorBanner, PageHeader, Skeleton } from "@/components/ui";
import { api, type ConfigInfo } from "@/lib/api";
import { formatNumber, formatTimestamp } from "@/lib/format";

export function ProjectsView() {
  const {
    projects,
    activeProjectId,
    setActiveProject,
    refreshProjects,
    loading,
    error: projectsError,
  } = useProject();
  const [config, setConfig] = useState<ConfigInfo | null>(null);
  const [name, setName] = useState("");
  const [projectId, setProjectId] = useState("");
  const [description, setDescription] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);
  const [deleting, setDeleting] = useState<string | null>(null);
  const [pendingDelete, setPendingDelete] = useState<{ id: string; label: string } | null>(null);

  useEffect(() => {
    let cancelled = false;
    api
      .config()
      .then((cfg) => {
        if (!cancelled) setConfig(cfg);
      })
      .catch(() => {});
    return () => {
      cancelled = true;
    };
  }, []);

  async function createProject(e: FormEvent<HTMLFormElement>) {
    e.preventDefault();
    if (!name.trim()) {
      setError("Project name is required.");
      return;
    }
    setBusy(true);
    setError(null);
    setNotice(null);
    try {
      const created = await api.createProject({
        ...(projectId.trim() ? { id: projectId.trim() } : {}),
        name: name.trim(),
        ...(description.trim() ? { description: description.trim() } : {}),
      });
      await refreshProjects();
      setName("");
      setProjectId("");
      setDescription("");
      setActiveProject(created.id);
      setNotice(`Created project "${created.name}" (${created.id}) and made it active.`);
    } catch (err) {
      setError(err instanceof Error ? err.message : "Failed to create project");
    } finally {
      setBusy(false);
    }
  }

  function deleteProject(id: string, label: string) {
    setPendingDelete({ id, label });
  }

  async function performDeleteProject(id: string) {
    setDeleting(id);
    setError(null);
    setNotice(null);
    try {
      await api.deleteProject(id);
      await refreshProjects();
      if (activeProjectId === id) setActiveProject("default");
      setNotice(`Deleted project ${id}.`);
    } catch (err) {
      setError(err instanceof Error ? err.message : "Failed to delete project");
    } finally {
      setDeleting(null);
      setPendingDelete(null);
    }
  }

  const displayedError = error ?? projectsError;
  const persistent = config?.storage_backend === "postgres";

  return (
    <div className="space-y-8">
      <PageHeader
        eyebrow="Workspace"
        title="Projects"
        description="Projects isolate documents, parsed sidecars, chunks, vectors, retrieval, parser routing and fallback. Switch projects from the sidebar at any time."
        actions={
          <button type="button" className="btn btn-secondary" onClick={() => void refreshProjects()} disabled={loading}>
            <IconRefresh className={`h-4 w-4 ${loading ? "animate-spin" : ""}`} />
            Refresh
          </button>
        }
      />

      {displayedError ? <ErrorBanner message={displayedError} onRetry={() => void refreshProjects()} /> : null}
      {notice ? (
        <div className="rounded-2xl border border-emerald-400/25 bg-emerald-400/10 px-4 py-3.5 text-sm text-emerald-100">
          {notice}
        </div>
      ) : null}
      {config && !persistent ? (
        <div className="rounded-2xl border border-amber-400/25 bg-amber-400/10 px-4 py-3.5 text-xs leading-relaxed text-amber-100">
          Storage is <code className="font-mono">memory</code>: projects and their data exist only while this server is
          running. Use <code className="font-mono">storage.backend=postgres</code> to persist and share projects with the
          CLI.
        </div>
      ) : null}

      <section className="card overflow-hidden">
        <div className="border-b border-white/[0.06] px-5 py-4 sm:px-6">
          <h2 className="text-sm font-semibold text-zinc-100">Create a project</h2>
          <p className="mt-0.5 text-xs text-zinc-500">
            Project IDs are lowercase slugs used by the CLI (<code className="font-mono">--project</code>) and API
            (<code className="font-mono">X-Project-ID</code>).
          </p>
        </div>
        <form onSubmit={(e) => void createProject(e)} className="grid gap-4 p-5 sm:grid-cols-2 sm:p-6">
          <div>
            <label className="label" htmlFor="project-name">
              Name
            </label>
            <input
              id="project-name"
              className="field"
              value={name}
              onChange={(e) => setName(e.target.value)}
              placeholder="Finance reports"
              autoComplete="off"
            />
          </div>
          <div>
            <label className="label" htmlFor="project-id">
              ID <span className="font-normal normal-case tracking-normal text-zinc-500">(optional)</span>
            </label>
            <input
              id="project-id"
              className="field font-mono text-xs"
              value={projectId}
              onChange={(e) => setProjectId(e.target.value)}
              placeholder="derived from name"
              autoComplete="off"
            />
          </div>
          <div className="sm:col-span-2">
            <label className="label" htmlFor="project-description">
              Description <span className="font-normal normal-case tracking-normal text-zinc-500">(optional)</span>
            </label>
            <input
              id="project-description"
              className="field"
              value={description}
              onChange={(e) => setDescription(e.target.value)}
              placeholder="What belongs in this project?"
              autoComplete="off"
            />
          </div>
          <div className="flex justify-end sm:col-span-2">
            <button type="submit" className="btn btn-primary" disabled={busy}>
              <IconDatabase className="h-4 w-4" />
              {busy ? "Creating…" : "Create project"}
            </button>
          </div>
        </form>
      </section>

      <section className="card overflow-hidden">
        <div className="flex items-center justify-between border-b border-white/[0.06] px-5 py-4 sm:px-6">
          <div>
            <h2 className="text-sm font-semibold text-zinc-100">Your projects</h2>
            <p className="mt-0.5 text-xs text-zinc-500">{formatNumber(projects.length)} project(s)</p>
          </div>
        </div>
        {loading && projects.length === 0 ? (
          <div className="space-y-3 p-5">
            {[0, 1].map((i) => (
              <Skeleton key={i} className="h-16 w-full" />
            ))}
          </div>
        ) : (
          <ul className="divide-y divide-white/[0.05]">
            {projects.map((project) => {
              const active = project.id === activeProjectId;
              return (
                <li key={project.id} className="flex flex-col gap-3 px-5 py-4 sm:flex-row sm:items-center sm:px-6">
                  <div className="min-w-0 flex-1">
                    <div className="flex flex-wrap items-center gap-2">
                      <span className="text-sm font-medium text-zinc-100">{project.name}</span>
                      <span className="rounded-md bg-white/5 px-1.5 py-0.5 font-mono text-[11px] text-zinc-400">
                        {project.id}
                      </span>
                      {project.id === "default" ? (
                        <span className="rounded-full border border-white/10 px-2 py-0.5 text-[10px] uppercase tracking-wide text-zinc-400">
                          default
                        </span>
                      ) : null}
                      {active ? (
                        <span className="inline-flex items-center gap-1 rounded-full border border-emerald-400/25 bg-emerald-400/10 px-2 py-0.5 text-[10px] font-medium text-emerald-300">
                          <IconCheck className="h-3 w-3" />
                          Active
                        </span>
                      ) : null}
                    </div>
                    {project.description ? <p className="mt-1 text-xs text-zinc-400">{project.description}</p> : null}
                    <p className="mt-1 text-[11px] text-zinc-500">
                      Created {formatTimestamp(project.created_at)} · Updated {formatTimestamp(project.updated_at)}
                    </p>
                  </div>
                  <div className="flex items-center gap-2">
                    {!active ? (
                      <button type="button" className="btn btn-secondary" onClick={() => setActiveProject(project.id)}>
                        Switch to project
                      </button>
                    ) : null}
                    {project.id !== "default" ? (
                      <button
                        type="button"
                        className="btn btn-danger"
                        onClick={() => void deleteProject(project.id, project.name)}
                        disabled={deleting === project.id}
                      >
                        <IconTrash className="h-4 w-4" />
                        {deleting === project.id ? "Deleting…" : "Delete"}
                      </button>
                    ) : null}
                  </div>
                </li>
              );
            })}
          </ul>
        )}
      </section>

      <ConfirmDialog
        open={pendingDelete !== null}
        title={pendingDelete ? `Delete project "${pendingDelete.label}"?` : "Delete project"}
        description="All documents, chunks, vectors, routing, originals and extracted files in this project will be permanently removed."
        confirmLabel="Delete project"
        busy={deleting !== null}
        onCancel={() => setPendingDelete(null)}
        onConfirm={() => {
          if (pendingDelete) return performDeleteProject(pendingDelete.id);
        }}
      />
    </div>
  );
}
