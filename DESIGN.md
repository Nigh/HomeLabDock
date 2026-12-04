# HomeLabDock Design System

## Authority and surface

The MIT-licensed [xianii-theme](https://github.com/Nigh/xianii-theme) is the visual authority. The authenticated application is an **Operate** surface: operators use it to understand reachability, inspect runtime observations, maintain declared infrastructure, and recover context. Keep the xianii and xianii-light palettes and their license notice in `web/src/theme.css`.

The interface must describe only observed or declared facts supplied by the Server. Never turn missing data into a healthy/down state, a zero value, or a made-up timestamp. Runtime observations and declared inventory remain visibly distinct.

## Design direction

Build a calm, compact operations workspace with familiar navigation and controls. The map and host list prioritize connection state and freshness. Logs, inventory, operational Markdown, Git, and settings keep their own task context while sharing one control and type vocabulary. Brand expression comes from precise xianii rose, violet, and teal accents; the UI does not need decorative illustrations, gradients, glass, or animated entry effects.

## Tokens and type

- Dark xianii is the default; light xianii is a complete alternate theme.
- Use the existing theme semantic colors for primary, secondary, accent, success, warning, error, and focus. Rose marks the primary action or current selection; status colors communicate state and include a text label.
- Surfaces use the app background, one panel surface, and one raised surface. Separate adjacent areas with a subtle 1px token-derived line; do not nest decorative cards.
- UI text uses Inter / Noto Sans SC from the theme. Use JetBrains Mono / Fira Code only for code, IDs, revisions, timestamps, and measurements.
- Product copy and labels target 12–16px with 1.45–1.6 line height. Headings use a fixed, restrained scale. Dense measurements may be smaller, but must remain legible and secondary.
- Use an 8px spacing rhythm, with 4px adjustments for compact groups. Controls and panels use the theme's 8px radius.
- Numeric observations use tabular numerals. Prose stays near 65–75 characters per line where the layout allows it.

## Navigation and layout

- Desktop: fixed side navigation groups Map, Hosts, and Logs under **Observe**; Inventory, Operations, and Git under **Workspace**; Settings under **System**. Keep connection state and sign-out in the sidebar footer.
- Mobile: use a labeled four-item bottom bar for Map, Hosts, Logs, and More. More exposes Inventory, Operations, Git, Settings, and Sign out. Reserve bottom safe-area space so it never covers content or actions.
- Keep one page heading with a concise task description and visible primary actions. Do not repeat the same status summary in multiple panels.
- On narrow screens, stack filters and forms, preserve all core actions, and turn host details into a full-width scrollable sheet. Tables may become compact rows, but keep the fact needed to interpret each row.
- Breakpoints are content-driven around 720px and 1024px. Verify at 320px, 390px, tablet width, and desktop width; no page-level horizontal overflow.

## Components and states

- Buttons, fields, tabs, and selects share one vocabulary. Touch targets are at least 44×44px on mobile; keyboard focus is always visible.
- Navigation and tabs expose their selected state to assistive technology. Accessible names include visible control text.
- Status includes a label and, when available, an observation time. Use **Checking**, **Reachable**, **Stale**, **Unavailable**, or **Not observed** as distinct states; disabled collectors say **Disabled**.
- Provide useful loading, empty, error, success, and disabled states. Empty states explain the next action. Scope empty log messages to the selected range and filters.
- Editors identify unsaved changes, protect drafts when changing pages, and warn before leaving the browser with unsaved data. Save actions are disabled until the draft is dirty.
- Git without a remote explains that the workspace is local and links to Settings. Missing or zero timestamps display as **Never** or **Not observed**, never as a calendar date.
- Dialogs are reserved for focused tasks such as enrollment and the terminal. Destructive actions require a clear confirmation.

## Accessibility and motion

- Meet WCAG 2.2 AA contrast for normal and large text in both themes. Do not use color alone to encode state.
- Support keyboard-only use, meaningful landmarks and headings, labeled fields, descriptive controls, and browser zoom/text scaling.
- Respect `prefers-reduced-motion`; transitions communicate state and never delay the task.
- Theme selection, text selection, caret, scrollbars, disabled states, and focus rings use the same semantic tokens.

## Content boundaries

- Prefer concise, factual infrastructure language. Explain the recovery action beside an error.
- Label configuration evidence and runtime candidates as unverified where appropriate.
- Do not imply tunnel, service, or health status that the collected data does not prove.
- Do not claim unavailable features or fabricate demo data.
