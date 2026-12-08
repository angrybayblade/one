import { ConsoleScreen } from "../../../console-screen";

export const metadata = { title: "Machine · One" };

// The Go server serves this exported page at the URL of each runtime VM.
// An underscore is invalid in a VM name, so the template cannot shadow a VM.
export function generateStaticParams() {
  return [{ slug: "_machine" }];
}

export default function MachinePage() {
  return <ConsoleScreen tab="machine" />;
}
