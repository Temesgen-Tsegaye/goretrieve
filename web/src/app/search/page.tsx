import type { Metadata } from "next";
import { Suspense } from "react";
import { SearchView } from "@/components/search-view";

export const metadata: Metadata = {
  title: "Retrieve",
};

function SearchFallback() {
  return (
    <div className="space-y-8">
      <div className="space-y-3">
        <div className="h-3 w-24 animate-pulse rounded bg-white/[0.06]" />
        <div className="h-9 w-64 animate-pulse rounded-lg bg-white/[0.06]" />
        <div className="h-4 w-full max-w-xl animate-pulse rounded bg-white/[0.04]" />
      </div>
      <div className="h-56 w-full animate-pulse rounded-2xl border border-white/[0.08] bg-zinc-900/50" />
    </div>
  );
}

export default function Page() {
  return (
    <Suspense fallback={<SearchFallback />}>
      <SearchView />
    </Suspense>
  );
}
