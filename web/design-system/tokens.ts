import type { SteelSettings } from "./steel-surface";

// One design system v1.0. Change this baseline deliberately, with a /design review.
export const DESIGN_SYSTEM_VERSION = "1.0.2";
export const APPROVED_MATERIAL: Readonly<SteelSettings> = Object.freeze({
  finish: "silver",
  roughness: 0.48,
  grain: 0.8,
});
export const SILVER_FINISH_LIFT = 0.124;
export const FINISHES = ["silver", "mixed", "dark"] as const;
export type Finish = (typeof FINISHES)[number];
