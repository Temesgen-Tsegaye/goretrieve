# goretrieve web UI

Next.js (App Router, TypeScript, Tailwind CSS) frontend for the goretrieve Gin
API. Created with `npx create-next-app@latest`.

```bash
npm install
npm run dev      # http://localhost:3000, proxies /api/* to http://localhost:8080
npm run lint
npm run build && npm run start
```

The Gin API must be running (from the repository root: `go run ./cmd/rag serve`).
Next.js rewrites `/api/:path*` to `${BACKEND_URL ?? "http://localhost:8080"}/api/:path*`;
see `next.config.ts`. To call a different API origin directly, set
`NEXT_PUBLIC_API_BASE` when building/running and allow the UI origin in
`server.cors_origins` in `rag.yaml`.

Routes:

- `/` — workspace overview (stats, pipeline config, quick search, recent docs)
- `/ingest` — paste text or upload a file with chunking options
- `/documents` — library list with filters and delete
- `/documents/[id]` — document metadata and chunk inspector
- `/search` — hybrid/keyword/vector retrieval, context preview, optional LLM answer
