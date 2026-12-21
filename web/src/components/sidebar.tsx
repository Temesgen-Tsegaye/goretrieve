"use client";

import Link from "next/link";
import { usePathname } from "next/navigation";
import { useEffect, useState } from "react";
import {
  IconDatabase,
  IconGrid,
  IconLayers,
  IconLibrary,
  IconSearch,
  IconShield,
  IconUpload,
} from "@/components/icons";
import { useProject } from "@/components/project-provider";
import { api } from "@/lib/api";

const links = [
  { href: "/", label: "Overview", icon: IconGrid, isActive: (p: string) => p === "/" },
  { href: "/ingest", label: "Ingest", icon: IconUpload, isActive: (p: string) => p.startsWith("/ingest") },
  { href: "/documents", label: "Library", icon: IconLibrary, isActive: (p: string) => p.startsWith("/documents") },
  { href: "/search", label: "Retrieve", icon: IconSearch, isActive: (p: string) => p.startsWith("/search") },
  { href: "/projects", label: "Projects", icon: IconDatabase, isActive: (p: string) => p.startsWith("/projects") },
  { href: "/settings", label: "Routing", icon: IconShield, isActive: (p: string) => p.startsWith("/settings") },
];

function Brand() {
  return (
    <Link href="/" className="flex items-center gap-3">
      <span className="flex h-9 w-9 shrink-0 items-center justify-center rounded-xl bg-gradient-to-br from-emerald-300 to-teal-500 text-zinc-950 shadow-lg shadow-emerald-500/25">
        <IconLayers className="h-5 w-5" />
      </span>
      <span className="leading-tight">
        <span className="block text-[15px] font-semibold tracking-tight text-zinc-50">goretrieve</span>
        <span className="block text-[10px] font-medium uppercase tracking-[0.18em] text-zinc-500">
          chunk · embed · retrieve
        </span>
      </span>
    </Link>
  );
}

export function Sidebar() {
  const pathname = usePathname();
  const [online, setOnline] = useState<boolean | null>(null);
  const [version, setVersion] = useState<string>("");
  const { projects, activeProjectId, setActiveProject, loading: projectsLoading } = useProject();

  useEffect(() => {
    let cancelled = false;
    async function ping() {
      try {
        const res = await api.health();
        if (!cancelled) {
          setOnline(res.status === "ok");
          setVersion(res.version || "");
        }
      } catch {
        if (!cancelled) setOnline(false);
      }
    }
    ping();
    const timer = window.setInterval(ping, 20_000);
    return () => {
      cancelled = true;
      window.clearInterval(timer);
    };
  }, []);

  return (
    <>
      <aside className="fixed inset-y-0 left-0 z-40 hidden w-[260px] flex-col border-r border-white/[0.06] bg-zinc-950/75 backdrop-blur-xl lg:flex">
        <div className="px-5 pb-6 pt-6">
          <Brand />
        </div>
        <div className="border-b border-white/[0.06] px-4 pb-4">
          <label className="label" htmlFor="sidebar-project">
            Project <span className="font-normal normal-case tracking-normal text-zinc-500">(workspace)</span>
          </label>
          <div className="flex items-center gap-2">
            <select
              id="sidebar-project"
              className="field py-2 text-xs"
              value={activeProjectId}
              disabled={projectsLoading}
              onChange={(e) => setActiveProject(e.target.value)}
            >
              {projects.length === 0 ? <option value="default">default</option> : null}
              {projects.map((project) => (
                <option key={project.id} value={project.id}>
                  {project.name} ({project.id})
                </option>
              ))}
            </select>
            <Link
              href="/projects"
              title="Manage projects"
              aria-label="Manage projects"
              className="flex h-9 w-9 shrink-0 items-center justify-center rounded-xl border border-white/10 bg-white/[0.03] text-zinc-400 transition hover:border-emerald-400/30 hover:text-emerald-300"
            >
              +
            </Link>
          </div>
          <p className="mt-2 text-[10px] leading-relaxed text-zinc-600">
            Ingest, routing, chunks and retrieval are isolated per project.
          </p>
        </div>
        <nav className="flex-1 space-y-1 px-3 pt-4" aria-label="Primary">
          <p className="px-3 pb-2 text-[10px] font-semibold uppercase tracking-[0.18em] text-zinc-600">Workspace</p>
          {links.map((link) => {
            const active = link.isActive(pathname);
            const Icon = link.icon;
            return (
              <Link
                key={link.href}
                href={link.href}
                className={`group flex items-center gap-3 rounded-xl px-3 py-2.5 text-sm font-medium transition ${
                  active
                    ? "border border-emerald-400/20 bg-emerald-400/10 text-emerald-200"
                    : "border border-transparent text-zinc-400 hover:bg-white/[0.04] hover:text-zinc-100"
                }`}
              >
                <Icon className={`h-4.5 w-4.5 ${active ? "text-emerald-300" : "text-zinc-500 group-hover:text-zinc-300"}`} />
                {link.label}
              </Link>
            );
          })}
        </nav>
        <div className="p-4">
          <div className="rounded-2xl border border-white/[0.07] bg-white/[0.03] p-3.5">
            <div className="flex items-center justify-between">
              <span className="text-[11px] font-medium uppercase tracking-wider text-zinc-500">Gin API</span>
              <span className="flex items-center gap-1.5 text-[11px] font-medium">
                <span
                  className={`h-1.5 w-1.5 rounded-full ${
                    online === null ? "bg-zinc-500" : online ? "bg-emerald-400 shadow-[0_0_8px_rgba(52,211,153,0.8)]" : "bg-rose-400"
                  }`}
                />
                <span className={online === false ? "text-rose-300" : "text-zinc-300"}>
                  {online === null ? "Checking" : online ? "Online" : "Offline"}
                </span>
              </span>
            </div>
            <p className="mt-2 text-[11px] leading-relaxed text-zinc-500">
              {online ? `Connected${version ? ` · ${version}` : ""}` : "Start it with `go run ./cmd/rag serve`."}
            </p>
          </div>
        </div>
      </aside>

      <header className="sticky top-0 z-40 border-b border-white/[0.06] bg-zinc-950/85 backdrop-blur-xl lg:hidden">
        <div className="flex items-center justify-between px-4 py-3">
          <Brand />
          <div className="flex items-center gap-3">
            <select
              aria-label="Active project"
              className="max-w-[140px] rounded-lg border border-white/10 bg-zinc-900 px-2 py-1 text-[11px] text-zinc-200"
              value={activeProjectId}
              disabled={projectsLoading}
              onChange={(e) => setActiveProject(e.target.value)}
            >
              {projects.length === 0 ? <option value="default">default</option> : null}
              {projects.map((project) => (
                <option key={project.id} value={project.id}>
                  {project.id}
                </option>
              ))}
            </select>
            <span className="flex items-center gap-1.5 text-[11px] text-zinc-400">
              <span className={`h-1.5 w-1.5 rounded-full ${online === false ? "bg-rose-400" : online ? "bg-emerald-400" : "bg-zinc-500"}`} />
              API
            </span>
          </div>
        </div>
        <nav className="flex gap-1 overflow-x-auto px-3 pb-2" aria-label="Primary mobile">
          {links.map((link) => {
            const active = link.isActive(pathname);
            const Icon = link.icon;
            return (
              <Link
                key={link.href}
                href={link.href}
                className={`flex shrink-0 items-center gap-2 rounded-lg px-3 py-1.5 text-xs font-medium transition ${
                  active ? "bg-emerald-400/10 text-emerald-200" : "text-zinc-400 hover:bg-white/5 hover:text-zinc-100"
                }`}
              >
                <Icon className="h-3.5 w-3.5" />
                {link.label}
              </Link>
            );
          })}
        </nav>
      </header>
    </>
  );
}
