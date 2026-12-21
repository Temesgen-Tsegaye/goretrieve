import type { Metadata } from "next";
import { Suspense } from "react";
import { ProjectPageBoundary, ProjectProvider } from "@/components/project-provider";
import { Sidebar } from "@/components/sidebar";
import "./globals.css";

export const metadata: Metadata = {
  title: {
    default: "goretrieve — chunk, embed, retrieve",
    template: "%s · goretrieve",
  },
  description:
    "Document ingestion, chunking and hybrid retrieval powered by a Go/Gin API and a Next.js UI.",
};

export default function RootLayout({ children }: Readonly<{ children: React.ReactNode }>) {
  return (
    <html lang="en" className="h-full">
      <body className="min-h-full font-sans">
        <ProjectProvider>
          <Suspense
            fallback={
              <>
                <div className="hidden lg:fixed lg:inset-y-0 lg:left-0 lg:block lg:w-[260px] lg:border-r lg:border-white/[0.06] lg:bg-zinc-950/40" />
                <div className="sticky top-0 z-40 h-[53px] border-b border-white/[0.06] bg-zinc-950/60 lg:hidden" />
              </>
            }
          >
            <Sidebar />
          </Suspense>
          <div className="lg:pl-[260px]">
            <main className="mx-auto w-full max-w-6xl px-4 py-8 sm:px-6 lg:px-10 lg:py-10">
              <ProjectPageBoundary>{children}</ProjectPageBoundary>
            </main>
          </div>
        </ProjectProvider>
      </body>
    </html>
  );
}
