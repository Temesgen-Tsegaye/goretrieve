"use client";

import Link from "next/link";
import { usePathname } from "next/navigation";
import { useEffect, useState } from "react";
import {
  IconGrid,
  IconLayers,
  IconLibrary,
  IconSearch,
  IconUpload,
} from "@/components/icons";
import { api } from "@/lib/api";

const links = [
  { href: "/", label: "Overview", icon: IconGrid, isActive: (p: string) => p === "/" },
  { href: "/ingest", label: "Ingest", icon: IconUpload, isActive: (p: string) => p.startsWith("/ingest") },
  { href: "/documents", label: "Library", icon: IconLibrary, isActive: (p: string) => p.startsWith("/documents") },
  { href: "/search", label: "Retrieve", icon: IconSearch, isActive: (p: string) => p.startsWith("/search") },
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
        <nav className="flex-1 space-y-1 px-3" aria-label="Primary">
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
          <span className="flex items-center gap-1.5 text-[11px] text-zinc-400">
            <span className={`h-1.5 w-1.5 rounded-full ${online === false ? "bg-rose-400" : online ? "bg-emerald-400" : "bg-zinc-500"}`} />
            API
          </span>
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
