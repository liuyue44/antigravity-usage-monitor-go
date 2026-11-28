---
status: superseded by ADR-0002
---

# Optimize Node.js Topology and Hot Paths Before Introducing Rust

Usage Monitor currently runs four concurrent V8 isolates across three processes (~299 MB RAM and ~58 s CPU in 20 minutes on Windows) due to overlapping Monitor Sidecar Host / Monitor Window-Bridge Daemon lifecycles, frequent synchronous JSON persistence, unthrottled polling, and a 2.2 MB uncompressed frontend bundle injected into the host window. We will first eliminate redundant processes/isolates, add dirty-checked persistence, adaptive backoff polling, DOM reflow guards, and bundle slimming directly in the upstream Node.js/JS codebase rather than rewriting the backend in Rust immediately, so we keep full compatibility with the 30-file upstream test suite and future upstream merges.

## Considered Options

- **Immediate Rust rewrite (cross-compiled via Chromebox)**: Could drop resident backend memory to ~10–15 MB, but hard-forks 50+ upstream `.mjs` backend modules and blocks straightforward upstream upgrades.
- **Node-first optimization with a measured Rust escape hatch (chosen)**: Reclaims the bulk of RAM/CPU waste without breaking upstream parity; only if post-optimization benchmarks still miss memory/CPU targets will we extract specific proven hotspots into a Chromebox-built Rust binary.

## Consequences

- Upstream `npm test` (`node --test test/*.test.mjs`) remains the primary regression gate.
- Any future Rust extraction requires new before/after measurements proving Node.js runtime overhead is still the dominant bottleneck after topology and I/O fixes.
