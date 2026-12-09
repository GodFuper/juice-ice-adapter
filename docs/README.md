# Juice ICE Adapter Documentation

`juice-ice-adapter` is a standalone C++20 NAT-traversal bridge for Forged Alliance Forever (FAF), built on `libjuice`.

## Quick starts

- [Quick start: CLI Bridge](quickstart-cli.md) — run `juice-ice-adapter` as a standalone process driven by JSON-RPC and GPGNet.
- [Quick start: C++ Core](quickstart-cpp.md) — embed `native_ice_core` in a C++20 application.

## Learn

- [Learn](learn.md) — how the Bridge, GPGNet, JSON-RPC, Peer Sessions, and Signalling fit together.

## Guides

- [Test code that uses Bridge](guides/test-with-bridge.md) — drive `Bridge` synchronously in unit and integration tests without leaking sockets.
- [Force TURN relay connections](guides/force-relay.md) — restrict ICE connectivity to TURN relay candidates.
- [E2E tests and telemetry](guides/e2e-and-telemetry.md) — run cross-compatibility, impairment, and real-game tests and export JSONL metrics.
- [Duplicate-ms test plan](guides/duplicate-ms-test-plan.md) — evaluation plan for measuring `--duplicate-ms 20` effectiveness and TURN relay auto-skip.
- [Optimization & improvement plan](guides/optimization-plan.md) — phased plan for event-loop efficiency, zero-allocation data plane, Windows UDP resilience, and relay setup latency.

## Reference

- [Reference](reference.md) — CLI flags, JSON-RPC methods and notifications, and C++20 public exports.
