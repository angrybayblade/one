import type { Metadata } from "next";
import { ShowroomLayout } from "./showroom";

export const metadata: Metadata = {
  title: "One / Design system v1.0",
  description:
    "A working study in graphite, stainless steel, and precision interfaces.",
};
export default function DesignLayout({
  children,
}: {
  children: React.ReactNode;
}) {
  return <ShowroomLayout>{children}</ShowroomLayout>;
}
