import type { Metadata } from "next";
import { Suspense } from "react";
import { IngestDetailView } from "@/components/ingest-detail-view";

export const metadata: Metadata = {
  title: "Ingest detail",
};

function IngestDetailFallback() {
  return (
    <div className="space-y-8">
      <div className="h-4 w-28 animate-pulse rounded bg-white/[0.06]" />
      <div className="space-y-3">
        <div className="h-3 w-24 animate-pulse rounded bg-white/[0.06]" />
        <div className="h-9 w-72 animate-pulse rounded-lg bg-white/[0.06]" />
      </div>
      <div className="h-44 w-full animate-pulse rounded-2xl border border-white/[0.08] bg-zinc-900/50" />
      <div className="h-28 w-full animate-pulse rounded-2xl border border-white/[0.08] bg-zinc-900/50" />
    </div>
  );
}

export default function Page() {
  return (
    <Suspense fallback={<IngestDetailFallback />}>
      <IngestDetailView />
    </Suspense>
  );
}
