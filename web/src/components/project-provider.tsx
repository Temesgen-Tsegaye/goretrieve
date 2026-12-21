"use client";

import { createContext, Fragment, useCallback, useContext, useEffect, useMemo, useState, type ReactNode } from "react";
import { api, type Project } from "@/lib/api";
import { DEFAULT_PROJECT_ID, getActiveProjectId, setActiveProjectId as persistActiveProjectId } from "@/lib/project";

interface ProjectContextValue {
  projects: Project[];
  activeProjectId: string;
  activeProject: Project | null;
  loading: boolean;
  error: string | null;
  setActiveProject: (id: string) => void;
  refreshProjects: () => Promise<void>;
}

const ProjectContext = createContext<ProjectContextValue | null>(null);

export function ProjectProvider({ children }: { children: ReactNode }) {
  const [projects, setProjects] = useState<Project[]>([]);
  const [activeProjectId, setActiveProjectId] = useState<string>(DEFAULT_PROJECT_ID);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);

  const refreshProjects = useCallback(async () => {
    try {
      const res = await api.projects();
      setProjects(res.projects);
      const stored = getActiveProjectId();
      const exists = res.projects.some((p) => p.id === stored);
      if (!exists && stored !== res.default_project_id) {
        persistActiveProjectId(res.default_project_id);
        setActiveProjectId(res.default_project_id);
      } else if (activeProjectId !== stored && res.projects.some((p) => p.id === activeProjectId)) {
        persistActiveProjectId(activeProjectId);
      }
      setError(null);
    } catch (err) {
      setError(err instanceof Error ? err.message : "Failed to load projects");
    } finally {
      setLoading(false);
    }
  }, [activeProjectId]);

  useEffect(() => {
    const stored = getActiveProjectId();
    setActiveProjectId(stored);
    void refreshProjects();
    const onChange = () => {
      const next = getActiveProjectId();
      setActiveProjectId(next);
    };
    window.addEventListener("goretrieve-project-change", onChange);
    return () => window.removeEventListener("goretrieve-project-change", onChange);
    // Run once on mount; refreshProjects uses current state but is safe to omit here.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  const setActiveProject = useCallback((id: string) => {
    const next = id.trim() || DEFAULT_PROJECT_ID;
    persistActiveProjectId(next);
    setActiveProjectId(next);
  }, []);

  const value = useMemo<ProjectContextValue>(() => {
    const activeProject = projects.find((p) => p.id === activeProjectId) ?? null;
    return {
      projects,
      activeProjectId,
      activeProject,
      loading,
      error,
      setActiveProject,
      refreshProjects,
    };
  }, [projects, activeProjectId, loading, error, setActiveProject, refreshProjects]);

  return <ProjectContext.Provider value={value}>{children}</ProjectContext.Provider>;
}

export function useProject(): ProjectContextValue {
  const ctx = useContext(ProjectContext);
  if (!ctx) throw new Error("useProject must be used inside ProjectProvider");
  return ctx;
}

// Remounts the current page subtree when the active project changes so every
// view performs a fresh project-scoped fetch.
export function ProjectPageBoundary({ children }: { children: ReactNode }) {
  const { activeProjectId } = useProject();
  return <Fragment key={activeProjectId}>{children}</Fragment>;
}
