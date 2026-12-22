import type { ReactNode } from "react";
import { Plus, type LucideIcon } from "lucide-react";
import s from "./composition.module.css";

export function PageHeading({
  context,
  qualifier,
  title,
  description,
  children,
}: {
  context: string;
  qualifier?: string;
  title: string;
  description: string;
  children?: ReactNode;
}) {
  return (
    <div className={s.titleRow}>
      <div>
        <div className={s.overline}>
          <span className={s.cross} aria-hidden="true">
            +
          </span>
          {context}
          {qualifier && <span className={s.dim}>/ {qualifier}</span>}
        </div>
        <h1>
          {title}
          <span>.</span>
        </h1>
        <p>{description}</p>
      </div>
      {children}
    </div>
  );
}

export function SectionHead({
  number,
  title,
  note,
  plain = false,
  children,
}: {
  number: string;
  title: string;
  note?: ReactNode;
  plain?: boolean;
  children?: ReactNode;
}) {
  return (
    <div className={`${s.sectionHead} ${plain ? s.plain : ""}`}>
      <div>
        <span className={s.sectionNumber} aria-hidden="true">{number}</span>
        <h2>{title}</h2>
      </div>
      {note && <span className={s.sectionNote}>{note}</span>}
      {children}
    </div>
  );
}

export function SectionAction({
  children,
  short,
  onClick,
  disabled,
}: {
  children: string;
  short?: string;
  onClick: () => void;
  disabled?: boolean;
}) {
  return (
    <button
      type="button"
      className={s.sectionAction}
      aria-label={children}
      aria-haspopup="dialog"
      onClick={onClick}
      disabled={disabled}
    >
      <span className={short ? s.fullLabel : undefined}>{children}</span>
      {short && <span className={s.shortLabel}>{short}</span>}
      <Plus size={16} aria-hidden="true" />
    </button>
  );
}

export function SteelPanel({
  children,
  className = "",
  label,
  surface = "silver",
}: {
  children: ReactNode;
  className?: string;
  label?: string;
  surface?: "graphite" | "silver";
}) {
  return (
    <section
      className={`${s.panel} ${className}`}
      data-steel={surface}
      aria-label={label}
    >
      {children}
    </section>
  );
}

export function StatusLight({
  state,
  children,
}: {
  state: "green" | "amber" | "red" | "neutral";
  children: ReactNode;
}) {
  return (
    <span className={`${s.led} ${s[state]}`}>
      <i aria-hidden="true" />
      {children}
    </span>
  );
}

export type ResourceMetric = {
  name: string;
  icon: LucideIcon;
  value: string;
  max: string;
  unit: string;
  percent: number;
};

export function ResourceStrip({ metrics }: { metrics: ResourceMetric[] }) {
  return (
    <div className={s.metricGrid}>
      {metrics.map(({ name, icon: Icon, value, max, unit, percent }) => (
        <div className={s.metric} key={name}>
          <div>
            <Icon size={12} aria-hidden="true" />
            {name}
          </div>
          <strong>
            {value}
            <small>
              / {max} {unit}
            </small>
          </strong>
          <div className={s.metricMeter} aria-hidden="true">
            <span
              style={{ width: `${Math.max(0, Math.min(100, percent))}%` }}
            />
          </div>
        </div>
      ))}
    </div>
  );
}
