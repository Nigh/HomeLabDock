# HomeLabDock Design System

## Authority

The MIT-licensed [xianii-theme](https://github.com/Nigh/xianii-theme) is the pinned visual system. `web/src/theme.css` vendors its framework-agnostic tokens and keeps its license notice. Use `data-theme="xianii"` or `data-theme="xianii-light"`; do not substitute generic dashboard colors.

## Surface

Mode: Operate. The primary surface is an infrastructure topology and status workspace for an owner or trusted AI agent. Scanability, truthful state, fast navigation, and visible recovery context take precedence over decorative effects.

## Tokens

- Dark theme is the default; light theme is available via the same root tokens.
- Primary: xianii rose; secondary: xianii violet; accent: xianii teal.
- Use theme semantic status colors for healthy, warning, error, and information.
- Typography uses Inter / Noto Sans SC for UI and JetBrains Mono / Fira Code for code, identifiers, and measurements.
- Keep the theme's 8px control and panel radii. Prefer subtle 1px separators; avoid glass effects and nested cards.

## Interaction

- Every control works by keyboard and has visible focus.
- Status always includes its freshness or timestamp; color is never its only signal.
- Topology selection opens contextual details without hiding the map on desktop; mobile may use a full-width detail view.
- Respect `prefers-reduced-motion`.

## Content

Use concise infrastructure language. Separate declared intent from observed state. Never invent live values or use sample values without an explicit demo label.
