"use client";

import Link from "next/link";
import { useRouter } from "next/navigation";
import { useEffect } from "react";

// Old bookmarks enter at the root. Replace them once so Back skips the alias.
export default function Home() {
  const router = useRouter();
  useEffect(() => {
    const hash = window.location.hash.slice(1);
    const code = new URLSearchParams(hash).get("device");
    if (code) {
      router.replace("/device/?code=" + encodeURIComponent(code));
      return;
    }
    const view = ["machines", "network", "activity", "settings"].includes(hash)
      ? hash
      : "machines";
    router.replace(`/${view}/${window.location.search}`);
  }, [router]);
  return (
    <main className="boot">
      <Link href="/machines/">Open machines</Link>
    </main>
  );
}
