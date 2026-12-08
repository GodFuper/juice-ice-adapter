# Juice ICE Adapter

Standalone clean-room C++20 replacement for FAF's `java-ice-adapter` built on top of `libjuice`.
Designed to be wire-compatible with vanilla **Forged Alliance** and FAF clients via GPGNet, JSON-RPC 2.0, and local UDP loopback relays.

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
                  [--bind-address <ip>] [--game-address <ip>] [--log-file <path>]
```

## Layout

- `src/netlink/` — `libjuice` ICE agent wrapper and signalling types.
- `src/bridge/` — JSON-RPC 2.0 server (`--rpc-port`), GPGNet TCP server (`--gpgnet-port`), and UDP peer relay.
- `src/main.cpp` — CLI argument parser and entry point.
