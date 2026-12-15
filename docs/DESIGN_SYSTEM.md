# One design system — v1.0.3

This is the approved baseline used by the main console and `/design/`. The showroom remains a local place to review future changes; its sliders do not update the console's approved defaults.

## Source of truth

- `web/design-system/tokens.ts`: version, approved material parameters, and supported appearances.
- `web/design-system/tokens.css`: neutral palette, typography families, geometry, material fallbacks, and shared logo sizing.
- `web/design-system/components.tsx` and `button.module.css`: shared buttons, logo mark, console theme, and appearance selector.
- `web/design-system/composition.tsx` and `composition.module.css` provide the shared page heading, numbered section heading, steel panel, resource strip, and status light.
- `web/design-system/material.tsx` and `material.module.css` pair the installation plate with the same finish picker, sliders, and status badge used in the showroom.
- `web/design-system/steel-surface.tsx`: shared procedural material renderer.
- `web/app/icon.svg`: canonical logo artwork, also used by the application. PNG-backed 16/32/48 px ICO and 180 px Apple touch assets are in `web/public/`.

Use these existing definitions when adding screens. Keep screen layout in the app stylesheet and demonstration-specific layout in the showroom module. Do not create a separate component appearance for an individual screen.

## Approved visual rules

| Area | Baseline |
|---|---|
| Default appearance | Silver; Mixed and Graphite remain available |
| Canvas / chrome | Silver: neutral black `#0F0F0F` canvas with steel chrome; Mixed/Graphite: carbon `#0B0D0F` canvas |
| Neutral accents | Nickel `#777F87`, steel `#BCC3CA`, frost `#EDF0F2` |
| Font | DM Sans, medium body/labels and semibold headings/actions |
| Technical text | IBM Plex Mono, weight 500 |
| Functional text | 12–13 px; 10–11 px for secondary technical annotations |
| Controls | 32 px height, 4 px radius |
| Panels | 5 px radius, 16 px grid gutter, shallow edges and soft shadows |
| Layout | Keep related items close together. Align repeated fields and actions on shared edges, with matching sizes, equal gutters, and balanced outer padding. |
| Tables | 56 px rows; hover at 4% white and selected state at 7% white |
| Materials | Roughness 0.48, brush depth 0.8 |
| Silver surface | Shader base 0.58 + finish lift 0.124 = 0.704, preserving the approved 10% increase over 0.64 |
| Actions | Lighter steel primary; graphite secondary; muted red destructive action |
| Status | Restrained green, amber, red, and neutral indicators with text labels |

In Mixed mode, use a carbon masthead and pair a brushed silver summary with graphite controls. Apply this pairing to host capacity, machine configuration, and the installation plate. Keep long lists on graphite. On Network, use the same brushed silver surface for App routing and App routes. In Graphite mode all surfaces are dark. In Silver mode the masthead and panels use silver steel with dark text. The surrounding canvas stays neutral black with light page headings.

Keep navigation labels visible on phones. Place the inventory above host details on narrow screens. In Settings, stack the appearance controls immediately below the installation plate.

## Compact layouts

Size each panel to its content. Keep an empty setting to a heading, a short state message, and its action. In populated lists, align identifying details, values, and row actions along consistent columns.

Pair related form fields in equal-width columns. Align the inputs even when a label wraps, and place helper text where it leaves neighboring controls level. Group actions in their own row. When space gets tight, stack fields or switch to labeled rows before any control overflows or hangs alone. Check empty, editing, and populated states at desktop and phone widths.

Keep short edits such as a route change beside the values they affect. Open multi-field or conditional editors in a console dialog with one action footer. Use a single 40 px row for credential records, a dedicated hostname column, and local horizontal scrolling on narrow screens. Give icon-only row actions a borderless 32 px target, an accessible name, a hover state, and a visible keyboard focus ring.

## Rendering and interaction

Steel is evenly lit and static. Do not add cursor highlights, radial spotlights, lighting overlays, or scroll-dependent lighting. Standard button hover and keyboard focus affordances remain.

Use the fleet panel in the showroom as the reference for graphite. On shorter panels, keep the same gradual change in brightness over the first 528 CSS pixels. Fit the bevel to the actual edges of each panel. Use the shared table heading tint so the grain stays visible under column labels.

A single offscreen WebGL context renders textures into component-owned 2D canvases. These textures move with their elements through browser compositing. Do not reintroduce a fixed canvas that needs to catch up with scrolling. CSS materials are the fallback when WebGL is unavailable; content and controls must remain readable and functional.

Keep text, form controls, tables, and focus handling in HTML. Textures are decorative, hidden from assistive technology, and ignore pointer input. Respect reduced-motion preferences.

Settings saves the finish, roughness, and brush depth in this browser under `one.appearance`, `one.roughness`, and `one.grain`. Reset restores all three defaults. The showroom keeps its own temporary settings. The canonical defaults are frozen in `APPROVED_MATERIAL`.

## Updating the baseline

Review changes in `/design/`, explicitly agree the new baseline, update the shared tokens/components, and increment the design-system version. Avoid local overrides that change material, action hierarchy, typography weight, or control geometry on one screen.

Run the production build and browser suite. Verify VM workflows, all appearances, mobile overflow, the static fallback, pixel stability under pointer movement, synchronous scroll alignment, translucent table hover, and all logo assets. Refresh screenshots for the affected screens.
