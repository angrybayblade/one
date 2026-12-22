"use client";

import { useEffect, useRef, type ReactNode } from "react";
import { createPortal } from "react-dom";
import { X } from "lucide-react";

export function Modal({
  title,
  subtitle,
  children,
  close,
  pending = false,
  dismissible = true,
}: {
  title: string;
  subtitle?: string;
  children: ReactNode;
  close: () => void;
  pending?: boolean;
  dismissible?: boolean;
}) {
  const panel = useRef<HTMLElement>(null);
  const dismiss = useRef(close);
  const working = useRef(pending);
  dismiss.current = close;
  working.current = pending || !dismissible;
  useEffect(() => {
    const previous = document.activeElement as HTMLElement | null;
    const background = Array.from(
      document.querySelectorAll<HTMLElement>(".app-shell > :not(.overlay)"),
    );
    const overflow = document.body.style.overflow;
    document.body.style.overflow = "hidden";
    background.forEach((el) => {
      el.inert = true;
    });
    const focusable = () =>
      Array.from(
        panel.current?.querySelectorAll<HTMLElement>(
          'button:not(:disabled), input:not(:disabled), textarea:not(:disabled), select:not(:disabled), a[href], [tabindex="0"]',
        ) || [],
      ).filter((el) => el.getClientRects().length > 0);
    const firstInput =
      panel.current?.querySelector<HTMLElement>("input:not(:disabled), textarea:not(:disabled), select:not(:disabled)");
    (
      firstInput ||
      panel.current?.querySelector<HTMLElement>(".modal-actions button") ||
      panel.current
    )?.focus();
    const handler = (e: KeyboardEvent) => {
      if (e.key === "Escape") {
        e.preventDefault();
        if (!working.current) dismiss.current();
      }
      if (e.key === "Tab") {
        const items = focusable();
        const first = items[0],
          last = items[items.length - 1];
        if (!first) {
          e.preventDefault();
          panel.current?.focus();
        } else if (
          e.shiftKey &&
          (document.activeElement === first ||
            document.activeElement === panel.current)
        ) {
          e.preventDefault();
          last.focus();
        } else if (!e.shiftKey && document.activeElement === last) {
          e.preventDefault();
          first.focus();
        }
      }
    };
    document.addEventListener("keydown", handler);
    return () => {
      document.removeEventListener("keydown", handler);
      document.body.style.overflow = overflow;
      background.forEach((el) => {
        el.inert = false;
      });
      if (previous?.isConnected) previous.focus();
    };
  }, []);
  // Dialogs opened inside panels share the shell's focus boundary and theme.
  const shell = typeof document !== "undefined" && document.querySelector(".app-shell");
  return shell && createPortal(
    <div className="overlay" onClick={() => !working.current && close()}>
      <section
        ref={panel}
        tabIndex={-1}
        aria-busy={pending}
        className="modal"
        data-steel="control"
        role="dialog"
        aria-modal="true"
        aria-label={title}
        onClick={(e) => e.stopPropagation()}
      >
        <header>
          <div>
            <h2>{title}</h2>
            {subtitle && <p>{subtitle}</p>}
          </div>
          {dismissible && <button
            className="icon-button"
            disabled={pending}
            aria-label="Close dialog"
            onClick={close}
          >
            <X size={19} />
          </button>}
        </header>
        {children}
      </section>
    </div>,
    shell,
  );
}
