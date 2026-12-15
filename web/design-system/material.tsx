"use client";

import type { ReactNode } from "react";
import { RotateCcw, SlidersHorizontal } from "lucide-react";
import { FinishPicker } from "./components";
import { APPROVED_MATERIAL, MATERIAL_RANGES } from "./tokens";
import type { RendererState, SteelSettings } from "./steel-surface";
import s from "./material.module.css";

export function StatusBadge({ title, version, error, children }: {
  title: string;
  version: string;
  error?: boolean;
  children: ReactNode;
}) {
  return (
    <div className={s.reviewBadge}>
      <span className={s.reviewDot} data-error={error} />
      <div>
        <strong>{title}</strong>
        <span>{children}</span>
      </div>
      <span className={s.reviewVersion}>{version}</span>
    </div>
  );
}

export function MaterialPlate({ title, label, detail, left, center, right }: {
  title: string;
  label: string;
  detail: string;
  left: ReactNode;
  center?: ReactNode;
  right: ReactNode;
}) {
  return (
    <div className={s.specimen} data-steel="silver">
      <div className={s.registrationTL} />
      <div className={s.registrationTR} />
      <div className={s.registrationBL} />
      <div className={s.registrationBR} />
      <div className={s.specimenTop}>
        <span>{label}</span>
        <span>{detail}</span>
      </div>
      <div className={s.specimenTitle}>{title}</div>
      <div className={s.specimenBottom}>
        <span>{left}</span>
        {center && <span className={s.center}>{center}</span>}
        <span>{right}</span>
      </div>
    </div>
  );
}

export function MaterialControls({ settings, renderer, onChange, title }: {
  settings: SteelSettings;
  renderer: RendererState;
  onChange: (settings: SteelSettings) => void;
  title?: string;
}) {
  const heading = title ?? "Material controls";
  return (
    <aside className={s.controls} data-steel="graphite" aria-label={heading}>
      <div className={s.controlHead}>
        <h2><SlidersHorizontal size={13} />{heading}</h2>
        <button
          className="icon-button"
          aria-label="Reset material controls"
          title="Reset material controls"
          onClick={() => onChange(APPROVED_MATERIAL)}
        >
          <RotateCcw size={12} />
        </button>
      </div>
      <FinishPicker
        className={s.finishSwitch}
        label={title}
        value={settings.finish}
        onChange={(finish) => onChange({ ...settings, finish })}
      />
      <div className={s.sliders}>
        {MATERIAL_RANGES.map(({ key, label, min, max }) => (
          <label key={key} htmlFor={`steel-control-${key}`}>
            <span>
              {label}
              <output>{settings[key].toFixed(2)}</output>
            </span>
            <input
              type="range"
              min={min}
              max={max}
              step="0.01"
              id={`steel-control-${key}`}
              value={settings[key]}
              disabled={renderer === "fallback"}
              onChange={(e) => onChange({ ...settings, [key]: e.target.valueAsNumber })}
            />
          </label>
        ))}
      </div>
      <div className={s.renderer}>
        <span className={`${s.rendererDot} ${renderer === "webgl" ? s.rendererLive : ""}`} />
        <span>
          {renderer === "webgl"
            ? "WebGL material renderer"
            : renderer === "starting"
              ? "Preparing material renderer"
              : "Static material fallback"}
        </span>
        <span>{renderer === "webgl" ? "GL" : "CSS"}</span>
      </div>
    </aside>
  );
}
