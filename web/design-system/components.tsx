"use client";
import {
  createContext,
  useContext,
  useEffect,
  useRef,
  useState,
  type ButtonHTMLAttributes,
  type ReactNode,
} from "react";
import { Check, Clipboard } from "lucide-react";
import { SteelSurface, type RendererState } from "./steel-surface";
import {
  APPROVED_MATERIAL,
  FINISHES,
  DESIGN_SYSTEM_VERSION,
  type Finish,
} from "./tokens";
import s from "./button.module.css";

export function Button({
  kind = "silver",
  className = "",
  children,
  ...props
}: ButtonHTMLAttributes<HTMLButtonElement> & {
  kind?: "silver" | "dark" | "ghost" | "danger";
}) {
  return (
    <button
      {...props}
      className={`${s.button} ${s[kind + "Button"]} ${className}`}
      data-steel={
        kind === "silver" ? "silver" : kind === "dark" ? "control" : undefined
      }
    >
      {children}
    </button>
  );
}
export function Copy({ value, label = "Copy" }: { value: string; label?: string }) {
  const [copied, setCopied] = useState(false);
  return (
    <button
      type="button"
      className="icon-button"
      title={copied ? "Copied" : label}
      aria-label={copied ? "Copied" : label}
      onClick={async () => {
        try {
          await navigator.clipboard.writeText(value);
          setCopied(true);
          setTimeout(() => setCopied(false), 1600);
        } catch {
          window.prompt("Copy this value", value);
        }
      }}
    >
      {copied ? <Check size={15} /> : <Clipboard size={15} />}
    </button>
  );
}

export function LogoMark() {
  return (
    <img
      className="one-logo"
      src="/icon.svg"
      alt=""
      width={26}
      height={28}
      aria-hidden="true"
    />
  );
}
const Theme = createContext<{
  finish: Finish;
  setFinish: (value: Finish) => void;
}>({ finish: APPROVED_MATERIAL.finish, setFinish: () => {} });
export function AppDesignSystem({ children }: { children: ReactNode }) {
  const root = useRef<HTMLDivElement>(null);
  const [finish, setFinish] = useState<Finish>(APPROVED_MATERIAL.finish);
  const [renderer, setRenderer] = useState<RendererState>("starting");
  useEffect(() => {
    try {
      const saved = localStorage.getItem("one.appearance");
      if (FINISHES.includes(saved as Finish)) setFinish(saved as Finish);
    } catch {}
  }, []);
  const choose = (value: Finish) => {
    setFinish(value);
    try {
      localStorage.setItem("one.appearance", value);
    } catch {}
  };
  return (
    <Theme.Provider value={{ finish, setFinish: choose }}>
      <div
        ref={root}
        className="one-system one-app"
        data-finish={finish}
        data-renderer={renderer}
        data-design-version={DESIGN_SYSTEM_VERSION}
      >
        <SteelSurface
          root={root}
          settings={{ ...APPROVED_MATERIAL, finish }}
          onState={setRenderer}
        />
        {children}
      </div>
    </Theme.Provider>
  );
}
export function FinishPicker({
  value,
  onChange,
  label = "Finish",
  className = "",
}: {
  value: Finish;
  onChange: (finish: Finish) => void;
  label?: string;
  className?: string;
}) {
  return (
    <fieldset className={`${s.finishSwitch} ${className}`}>
      <legend>{label}</legend>
      {(["mixed", "dark", "silver"] as const).map((finish) => (
        <button
          key={finish}
          type="button"
          aria-pressed={value === finish}
          onClick={() => onChange(finish)}
        >
          {finish === "dark"
            ? "Graphite"
            : finish === "mixed"
              ? "Mixed"
              : "Silver"}
        </button>
      ))}
    </fieldset>
  );
}

export function AppearanceControl() {
  const { finish, setFinish } = useContext(Theme);
  return (
    <FinishPicker label="Appearance" value={finish} onChange={setFinish} />
  );
}
