import type { ReactNode } from "react";
import { Terminal } from "lucide-react";
import { Copy } from "../../design-system/components";
import s from "./docs.module.css";

export function Commands({ where, children }: { where: string; children: string }) {
  return (
    <div className={s.commands}>
      <div className={s.commandBar}>
        <span><Terminal size={13} aria-hidden="true" />{where}</span>
        <Copy value={children} label={`Copy commands for ${where}`} />
      </div>
      <pre tabIndex={0} aria-label={`Commands for ${where}`}><code>{children}</code></pre>
    </div>
  );
}

export const checkout = `git clone https://github.com/angrybayblade/one.git
cd one`;
export const pathSetup = 'export PATH="$HOME/.local/bin:$PATH"';
export const hostLoginCheck = `ssh -o BatchMode=yes -o StrictHostKeyChecking=yes root@203.0.113.10 'if [ "$(id -u)" = 0 ]; then id -u; else sudo -n id -u; fi'`;
export const readToken = `printf 'Paste Cloudflare token, then press Enter: '; IFS= read -rs CLOUDFLARE_API_TOKEN && export CLOUDFLARE_API_TOKEN; printf '\\n'`;

type Step = {
  slug: string;
  title: string;
  content: ReactNode;
  expect: string;
  trouble: ReactNode;
};

export type Guide = {
  slug: string;
  title: string;
  description: string;
  steps: Step[];
  resume?: { href: string; label: string };
};
