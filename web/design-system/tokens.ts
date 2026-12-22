import type { SteelSettings } from "./steel-surface";

// One design system v1.0. Change this baseline deliberately, with a /design review.
export const DESIGN_SYSTEM_VERSION = "1.0.4";
export const APPROVED_MATERIAL: Readonly<SteelSettings> = Object.freeze({
  roughness: 0.48,
  grain: 0.8,
});
export const SILVER_BASE = 0.704;
export const MATERIAL_RANGES = [
  { key: "roughness", label: "Roughness", min: 0.15, max: 0.9 },
  { key: "grain", label: "Brush depth", min: 0, max: 1.5 },
] as const;
