# Juice ICE Adapter

Standalone clean-room C++20 replacement for FAF's `java-ice-adapter` built on top of `libjuice`.
Designed to be wire-compatible with vanilla **Forged Alliance** and FAF clients via GPGNet, JSON-RPC 2.0, and local UDP loopback relays.

## Download

Prebuilt binaries with static CRT (Windows x64) and `SHA256SUMS.txt` are published on [GitHub Releases](https://github.com/GodFuper/juice-ice-adapter/releases):

- **Windows x64:** `juice-ice-adapter.exe` (standalone binary, no runtime DLL dependencies)
- **Linux x64:** `juice-ice-adapter-<tag>-linux-x64.tar.gz`

## Build

Requires CMake 3.24+ and a C++20 compiler.
By default, CMake fetches `libjuice` v1.7.4, `nlohmann/json` v3.11.3, and `googletest` v1.15.2 via `FetchContent` (or you can pass `-DNATIVE_ICE_LIBJUICE_DIR=<path>` to use a local `libjuice` copy).

```powershell
cmake --preset windows-x64-release
cmake --build --preset windows-x64-release
ctest --test-dir build/windows-x64-release -C Release --output-on-failure
```

## Usage (Java ICE Adapter compatible CLI)

```text
juice-ice-adapter --id <player_id> --login <login> --rpc-port <port> --gpgnet-port <port>
                  [--game-id <id>] [--lobby-port <port>] [--force-relay]
                  [--duplicate-ms <ms>] [--bind-address <ip>]
                  [--game-address <ip>] [--log-file <path>]
```

## CI & Releases

- **CI ([`.github/workflows/ci.yml`](.github/workflows/ci.yml)):** runs `build-and-test` (`windows-2022` and `ubuntu-latest`, including `ctest`, Go E2E suite, and `scripts/check-docs.py`) and `sanitizers` (`linux-asan` / `linux-tsan`) on every push/PR to `master`. The `net-compat` job (`faf-ice-adapter.jar` compatibility matrix) is triggered manually via `workflow_dispatch`.
- **Releases ([`.github/workflows/release.yml`](.github/workflows/release.yml)):** triggered by pushing a `v*` tag or via `workflow_dispatch`; builds, tests, and publishes `juice-ice-adapter.exe`, `juice-ice-adapter-<tag>-linux-x64.tar.gz`, and `SHA256SUMS.txt` to GitHub Releases.

## Documentation

See [docs/README.md](docs/README.md) for quick starts, architecture overview, testing guides, and full CLI/JSON-RPC/C++ reference.

## Layout

- `src/netlink/` — `libjuice` ICE agent wrapper and signalling types.
- `src/bridge/` — JSON-RPC 2.0 server (`--rpc-port`), GPGNet TCP server (`--gpgnet-port`), and UDP peer relay.
- `src/main.cpp` — CLI argument parser and entry point.
