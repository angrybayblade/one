import { ConsoleScreen } from "../../console-screen";

export const metadata = { title: "Claim dashboard · One", robots: { index: false } };

export default function ClaimPage() {
  return <ConsoleScreen tab="machines" claimPage />;
}
