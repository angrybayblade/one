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
import { SteelSurface, type RendererState, type SteelSettings } from "./steel-surface";
import {
  APPROVED_MATERIAL,
  FINISHES,
  MATERIAL_RANGES,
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
  settings: SteelSettings;
  renderer: RendererState;
  onChange: (value: SteelSettings) => void;
}>({ settings: APPROVED_MATERIAL, renderer: "starting", onChange: () => {} });

export function useAppearance() {
  return useContext(Theme);
}

export function AppDesignSystem({ children }: { children: ReactNode }) {
  const root = useRef<HTMLDivElement>(null);
  const [settings, setSettings] = useState<SteelSettings>(APPROVED_MATERIAL);
  const [renderer, setRenderer] = useState<RendererState>("starting");
  useEffect(() => {
    try {
      const saved = { ...APPROVED_MATERIAL };
      const finish = localStorage.getItem("one.appearance") as Finish;
      if (FINISHES.includes(finish)) saved.finish = finish;
      for (const { key, min, max } of MATERIAL_RANGES) {
        const value = localStorage.getItem("one." + key);
        if (value !== null && Number(value) >= min && Number(value) <= max) {
          saved[key] = Number(value);
        }
      }
      setSettings(saved);
    } catch {}
  }, []);
  const choose = (value: SteelSettings) => {
    setSettings(value);
    try {
      localStorage.setItem("one.appearance", value.finish);
      for (const { key } of MATERIAL_RANGES) {
        localStorage.setItem("one." + key, String(value[key]));
      }
    } catch {}
  };
  return (
    <Theme.Provider value={{ settings, renderer, onChange: choose }}>
      <div
        ref={root}
        className="one-system one-app"
        data-finish={settings.finish}
        data-renderer={renderer}
        data-design-version={DESIGN_SYSTEM_VERSION}
      >
        <SteelSurface
          root={root}
          settings={settings}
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
