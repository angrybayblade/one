import Link from "next/link";
import { ArrowUpRight } from "lucide-react";
import type { ReactNode } from "react";
import { AppDesignSystem, LogoMark } from "../../design-system/components";
import s from "./docs.module.css";

export default function DocsLayout({ children }: { children: ReactNode }) {
  return (
    <AppDesignSystem>
      <a className="skip-link" href="#reading">Skip to guide</a>
      <header className={s.mast} data-steel="graphite">
        <nav aria-label="Documentation navigation" className={s.mastInner}>
          <a className="brand" href="/machines/" aria-label="One home">
            <LogoMark /><span>one<span className="brand-dot">.</span></span>
          </a>
          <Link href="/docs/" className={s.docsLink}>Documentation</Link>
          <a href="/machines/" className={s.consoleLink}>Open console <ArrowUpRight size={14} /></a>
        </nav>
      </header>
      <main id="reading" tabIndex={-1} className={s.main}>{children}</main>
    </AppDesignSystem>
  );
}
