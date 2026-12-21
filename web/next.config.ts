import type { NextConfig } from "next";

const backend = (process.env.BACKEND_URL ?? "http://localhost:8080").replace(/\/+$/, "");
const root = process.cwd();

const nextConfig: NextConfig = {
  outputFileTracingRoot: root,
  cacheComponents: true,
  partialPrefetching: true,
  experimental: {
    // Allow large document/ZIP uploads through the /api proxy. Next.js
    // defaults to buffering only the first 10 MB, which truncates uploads
    // and makes the backend fail with "unexpected EOF".
    proxyClientMaxBodySize: "1gb",
  },
  async rewrites() {
    return [
      {
        source: "/api/:path*",
        destination: `${backend}/api/:path*`,
      },
    ];
  },
  turbopack: {
    root,
    rules: {
      "*.css": {
        loaders: ["@tailwindcss/turbopack"],
        as: "*.css",
      },
    },
  },
};

export default nextConfig;
