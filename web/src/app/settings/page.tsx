import type { Metadata } from "next";
import { RoutingSettings } from "@/components/routing-settings";

export const metadata: Metadata = {
  title: "Routing",
};

export default function Page() {
  return <RoutingSettings />;
}
