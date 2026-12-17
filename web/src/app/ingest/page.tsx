import type { Metadata } from "next";
import { IngestView } from "@/components/ingest-view";

export const metadata: Metadata = {
  title: "Ingest",
};

export default function Page() {
  return <IngestView />;
}
