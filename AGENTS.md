## Agent skills

### Issue tracker

Issues and specs are tracked in GitHub Issues (`GodFuper/juice-ice-adapter`). See `docs/agents/issue-tracker.md`.

### Triage labels

Standard five triage labels (`needs-triage`, `needs-info`, `ready-for-agent`, `ready-for-human`, `wontfix`). See `docs/agents/triage-labels.md`.

### Domain docs

Single-context layout (`GLOSSARY.md` and `docs/adr/` at repo root). See `docs/agents/domain.md`.

### User docs & verification

- Run `scripts/verify.ps1` (build, `ctest`, `python scripts/check-docs.py --compile-examples`).
- When changing CLI flags, JSON-RPC methods, or public headers in `native_ice_core`, update `docs/reference.md`.
- When adding a new page under `docs/`, run `python scripts/check-docs.py --update-urls` and link it in `docs/README.md`.
- When changing `src/bridge/` or `src/netlink/`, run `tests/e2e` (`go test ./...`); see `docs/guides/e2e-and-telemetry.md`.
