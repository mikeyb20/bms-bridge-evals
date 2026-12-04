# ADR 0002: One distroless image for every lab component

- Status: Accepted (M-01)
- Date: 2026-12-03

## Context

The bridge repo's compose file needs sims, faultbox, webhook-tap and faultctl from this repo at a pinned version. M-02 needs something to pin before the real components exist.

## Options

1. One image per component (`…/ahu-sim`, `…/faultbox`, …).
2. One image, one static binary `evalkit`, component picked by the first argument.

## Decision

Option 2: `ghcr.io/mikeyb20/bms-bridge-evals:<tag>`, entrypoint `/evalkit`, built on `gcr.io/distroless/static-debian12:nonroot`. At v0.0.1 each component is a placeholder that answers `GET /healthz`. Because distroless has no shell or curl, `evalkit healthcheck` probes `/healthz` for compose health checks.

## Why (efficiency)

| | Per-component images | One image |
| --- | --- | --- |
| Pins in bridge compose | 5 tags to keep in step | 1 tag, versions can't drift apart |
| Build time | 5 builds | 1 build |
| Pull size | 5 small layers | 1 layer (~10 MB) shared by all services |
| Isolation | Better | Same runtime isolation (separate containers) |

## Consequences

- The release workflow publishes on tag push only; `main` is never published.
- A component that needs a non-Go runtime later (v2 C BACnet sim) gets its own image then.
- GHCR packages may start private on first publish; Michael flips it public once [VERIFY].

## How we'd improve it

Publish by digest and have the bridge pin the digest, not just the tag; sign images with cosign.
