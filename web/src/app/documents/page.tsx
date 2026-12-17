import type { Metadata } from "next";
import { DocumentsView } from "@/components/documents-view";

export const metadata: Metadata = {
  title: "Library",
};

export default function Page() {
  return <DocumentsView />;
}
