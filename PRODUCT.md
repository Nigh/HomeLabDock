# Product

<!-- impeccable:product-schema 1 -->

## Platform

web

## Stack

delegated: Go server and client, Svelte 5 with TypeScript/Vite, SQLite, Docker Compose, and GitHub Actions, as specified in the project brief.

## Users

A homelab owner and trusted AI coding agents maintaining roughly 4–20 distributed servers, often across unreliable or cross-border links.

## Product Purpose

HomeLabDock gives operators a persistent map of their infrastructure, current observations, historical context, and standard SSH access through one self-hosted control plane. Success means they can understand and maintain their systems without replacing existing service managers or depending on the control plane for production availability.

## Positioning

A connectivity, observability, and operational context layer for small distributed homelabs. Existing services remain under Docker, Compose, PM2, systemd, FRP, and native tools; trusted agents administer hosts through ordinary SSH and Git.

## Operating Context

The central Server runs on a home NAS behind Cloudflare Tunnel. One Client per managed host initiates outbound connections. Hosts may sit behind NAT, have unreliable cross-border connectivity, or become unreachable while their services continue running. The infrastructure Git repository remains usable when the Server is offline.

## Capabilities and Constraints

The supplied implementation specification is authoritative. Required boundaries include outbound-only Client connections, end-to-end OpenSSH identity and host key verification, a Client restricted to its configured SSH endpoint, no mandatory external database or orchestration service, and separate declared and observed state. Logs, metrics, credentials, and snapshots have different storage and retention requirements. Do not claim an unimplemented feature as available.

## Brand Commitments

Use the MIT-licensed [xianii-theme](https://github.com/Nigh/xianii-theme) for the UI. Preserve its xianii and xianii-light design tokens and license notice.

## Evidence on Hand

The user's complete product and acceptance specification is the source of product requirements. No production telemetry, customers, or deployment evidence exists yet; do not fabricate it.

## Product Principles

- Standard SSH, Git, and native host tools remain the operational interfaces.
- Failure of HomeLabDock must not interrupt managed services.
- Declared intent and observed runtime state remain distinct.
- Unavailable data is unknown or stale, not fabricated as down.
- Keep current operational knowledge concise and independently useful.

## Accessibility & Inclusion

The web UI must support keyboard navigation, visible focus, sufficient contrast, responsive mobile layouts, and reduced motion.
