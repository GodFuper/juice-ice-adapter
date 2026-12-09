# `juice-ice-adapter` Optimization & Improvement Plan

> [!NOTE]
> This plan targets concrete bottlenecks and edge cases observed in the current `native_ice_core` implementation ([`src/bridge/`](../../src/bridge/Bridge.cpp), [`src/netlink/`](../../src/netlink/IceAgent.cpp)) and in the three-way E2E benchmarks ([`ANALYSIS.md`](../../tests/e2e/ANALYSIS.md)). Every change must preserve 100% wire compatibility with `faf-ice-adapter.jar` and `downlords-faf-client` (`JJsonPeer`, JSON-RPC 2.0, GPGNet binary framing).

---

## 1. Goals & Constraints

- **Preserve wire compatibility**: No changes to GPGNet binary framing, JSON-RPC 2.0 methods/notifications, or `CandidatesMessage` JSON schema.
- **Keep `native_ice_core` lean**: No new third-party dependencies and no custom forks of `libjuice` unless profiling proves an upstream `libjuice` limitation cannot be solved via configuration.
- **Maintain thread safety**: All changes must pass the `linux-tsan` CI job without new suppressions.
- **Do not duplicate engine-side loss mitigation**: Updated `ForgedAlliance.exe` builds already implement `net_DuplicateGapMs` / `net_GameChannel`; `--duplicate-ms` remains opt-in (`-1` by default), though its hot path should still be allocation-free for users on older builds.

---

## 2. Workstreams

### Workstream 1: Event Loop & `poll`/`WSAPoll` Efficiency (`Bridge`)

**Current state** ([`Bridge.cpp`](../../src/bridge/Bridge.cpp)):
- `Bridge::Run()` allocates and rebuilds `std::vector<pollfd> fds` on every loop iteration.
- `WSAPoll` / `poll` is called with a fixed `2 ms` timeout (`500 Hz` wakeups even when idle), paired with `timeBeginPeriod(1)` on Windows.
- `Bridge::PollOnce()` ignores `revents` and unconditionally calls `AcceptRpc()`, `AcceptGpg()`, `ReadRpc()`, `ReadGpg()`, `FlushTcp()`, and `PeerSession::PollUdpToIce()` for every peer on every iteration.

**Planned changes**:
1. **Reusable `pollfd` storage with safe ID tags**: Store `mPollFds` and a parallel tag list in `Bridge::Run()` to eliminate per-tick heap allocations. Store `remoteId` (`std::int64_t`) rather than raw `PeerSession*` in peer tags: `ReadRpc()` (`onDisconnectFromPeer`) can erase entries from `mPeers` mid-iteration, so `Run()` must look up `mPeers.find(remoteId)` before calling `PollUdpToIce()` and verify `sock != kInvalidSocket` before `FlushTcp()`.
2. **Readiness-driven dispatch (`revents`)**:
   - In `Bridge::Run()`, dispatch `Accept*` on `POLLIN`, `Read*` and `PollUdpToIce()` on `POLLIN | POLLERR | POLLHUP`, and `FlushTcp()` on `POLLOUT | POLLERR | POLLHUP` so peer disconnects and socket errors are handled immediately.
   - Keep `Bridge::PollOnce()` intact for synchronous unit/integration tests ([`test-with-bridge.md`](test-with-bridge.md)), where `Run()` is not used.
3. **Wakeup channel + dynamic `poll` timeout**:
   - Add a non-blocking wakeup fd (`eventfd`/pipe on POSIX, loopback socketpair on Windows) registered in `mPollFds` (`POLLIN`), signaled by `PeerSession` `libjuice` worker callbacks (`onStateChanged`, `onGatheringDone` via an `onWakeup` callback) and `Bridge::RequestStop()`, and drained on wakeup.
   - Expose `PeerSession::NextWakeup(now)` returning the earliest `mPendingDuplicates.front().sendAt` (or `std::nullopt` when empty).
   - Compute the `poll` timeout as `min(earliestDuplicateDelta, idleTimeoutMs)` (e.g., `25 ms` when idle, `1–2 ms` when duplicates are queued). Because `libjuice` worker callbacks and incoming sockets wake `poll` immediately, increasing the idle timeout adds zero signaling latency.
   - Keep `PeerSession::Tick(now)` running on every wakeup for state changes, gathering-done delivery, and 1 s echo keepalives.

**Verification**:
- Existing `BridgeIntegrationTests` and `linux-tsan`.
- Compare idle CPU usage and `TestBenchmarkAdapters` RTT/setup latency before and after.

---

### Workstream 2: Zero-Allocation Data Plane in `PeerSession`

**Current state** ([`PeerSession.h`](../../src/bridge/PeerSession.h), [`PeerSession.cpp`](../../src/bridge/PeerSession.cpp)):
- `PollUdpToIce()` allocates a `64 KiB` buffer (`std::uint8_t buf[65536]`) on the stack on every call.
- When `mDuplicateMs > 0`, each outgoing game packet allocates a `std::vector<std::uint8_t>` on the heap inside `std::deque<PendingDuplicate>`.

**Planned changes**:
1. **Member receive buffer**: Move the `65536`-byte UDP receive buffer into `PeerSession` (`std::array<std::uint8_t, 65536> mRecvBuf`, left uninitialized with `mRecvBuf[0] = 'd'` set once in the constructor) so `PollUdpToIce()` performs no large stack reservation or per-peer zero-fill.
2. **Pre-allocated ring buffer for delayed duplicates**:
   - Replace `std::deque<PendingDuplicate>` (cap `256`) with a fixed-capacity `256`-slot ring buffer where each slot owns a reusable `std::vector<std::uint8_t>` populated via `pkt.assign(buf, buf + pktSize)`.
   - Clearing on disconnect/relay (`mPendingDuplicates.clear()`) resets `head`/`tail`/`count` indices without freeing slot capacity.

**Verification**:
- `PeerSessionTests` (256-slot cap overflow behavior, FIFO ordering, relay auto-skip).
- `TestDuplicateMsReducesLoss` and `TestBenchmarkAdapters` with `--duplicate-ms 20`.

---

### Workstream 3: Windows UDP Socket Resilience (`Socket.h` & `PeerSession`)

**Current state** ([`Socket.h`](../../src/bridge/Socket.h), [`PeerSession.cpp`](../../src/bridge/PeerSession.cpp)):
- `BindUdpLoopback()` on Windows does not disable `SIO_UDP_CONNRESET`.
- If `ForgedAlliance.exe` has not yet bound `mGameLobbyPort` or restarts, an ICMP Port Unreachable causes the next `recvfrom()` on `mUdp` to fail with `WSAECONNRESET`.
- `PeerSession::PollUdpToIce()` treats any `n < 0` other than `WouldBlock()` as a stop condition, aborting the drain loop for that tick.

**Planned changes**:
1. **Disable `SIO_UDP_CONNRESET` on Windows**: Include `<mswsock.h>` under `#ifdef _WIN32` in `Socket.h` and call `WSAIoctl` with `SIO_UDP_CONNRESET` (`FALSE`) after `bind()` in `BindUdpLoopback()`.
2. **Transient UDP error helper (strictly separate from `WouldBlock()`)**: Add `IsTransientUdpError()` in `Socket.h` (`WSAECONNRESET`, `WSAEMSGSIZE` on Windows; `ECONNREFUSED`, `EINTR` on POSIX — **excluding** `WSAEWOULDBLOCK`/`EWOULDBLOCK`/`EAGAIN`). In `PollUdpToIce()`, keep `if (WouldBlock()) break;` first, then `if (IsTransientUdpError()) continue;` so the loop exits when the socket is empty without stalling on transient ICMP/datagram errors.

**Verification**:
- Add a unit test in `PeerSessionTests` that sends a packet to an unbound loopback port before binding the receiver, verifying `PollUdpToIce()` continues receiving subsequent packets without stalling on Windows.

---

### Workstream 4: Relay Setup Latency Investigation & Optimization

**Current state** ([`ANALYSIS.md`](../../tests/e2e/ANALYSIS.md)):
- `juice_direct` establishes a link in `150 ms` (on par with `faf-netbridge`'s `149 ms`).
- `juice_relay` takes `700 ms` (`Lobby -> Launching`), compared to `248 ms` for `faf-netbridge`.

**Planned changes**:
1. **Instrument the relay timeline**: Log or record monotonic timestamps for `IceAgent::Start()`, `onGatheringDone`, `OnRemoteIceMsg()`, `IceState::Connected`, and `Bridge` `GameState -> Launching` in `TestBenchmarkAdapters` (`CompatJuiceJuiceRelay`).
2. **Isolate the `~450 ms` gap**:
   - Check `libjuice` candidate gathering behavior with `stunHost` + `turnServers`: in `IceAgent::Start()`, only the first `stunHost` is passed, `PeerSession::CreateAndStartAgent()` does not pass `mForceRelay` to `IceAgent` (so `libjuice` still gathers `host`/`srflx` candidates via STUN before `ParseLocalSdp(..., mForceRelay)` strips them), and `PeerSession` waits for full `gatheringDone` before emitting `CandidatesMessage`.
   - Evaluate whether skipping STUN when `mForceRelay` is set, adjusting `libjuice` gathering timeouts, or `Bridge` polling/TURN allocation round-trips account for the delay.
3. **Apply targeted fix**: Optimize `IceAgent` server configuration / gathering flow based on measured timings without breaking compatibility with `faf-ice-adapter.jar`.

**Verification**:
- `TestBenchmarkAdapters` (`juice_relay` target: reduce `Lobby -> Launching` from `700 ms` toward `< 350 ms` without regressing `CompatJarJuiceRelay`).

---

### Workstream 5: Zero-Copy SDP Parsing (`Signal.cpp`)

**Current state** ([`Signal.cpp`](../../src/netlink/Signal.cpp)):
- `ParseLocalSdp()` constructs an `std::istringstream` for the full SDP string and another `std::istringstream` for every `a=candidate:` line, using `std::stoll` / `std::stoi` with `try/catch`.

**Planned changes**:
- Replace `std::istringstream` and `std::stoi`/`std::stoll` in `ParseLocalSdp()` with `std::string_view` line/token scanning and `std::from_chars` (verifying `ec == std::errc{} && ptr == token.data() + token.size()` to reject trailing non-digit characters).
- Change `SdpTypeToFafType` to accept `std::string_view` to avoid per-candidate `std::string` allocations.
- Keep [`Signal.h`](../../src/netlink/Signal.h) public signatures unchanged.

**Verification**:
- All existing `SignalTests` (round-trip SDP/JSON, malformed lines, `forceRelay` filtering).

---

## 3. Phased Rollout & Verification Gate

| Phase | Scope | Risk | Gate |
|---|---|---|---|
| **Phase 1** | Workstream 3 (`SIO_UDP_CONNRESET`) + Workstream 5 (`Signal.cpp` `string_view`) | Low | `scripts/verify.ps1`, new UDP transient-error test |
| **Phase 2** | Workstream 2 (`PeerSession` ring buffer & member buffer) + Workstream 1 (`Bridge` `revents` dispatch & dynamic `poll` timeout) | Medium | `scripts/verify.ps1`, `linux-tsan` CI, `TestBenchmarkAdapters`, `TestImpairLossAndJitter` |
| **Phase 3** | Workstream 4 (Relay setup profiling & optimization) | Medium | `CompatJarJuiceRelay`, `CompatJuiceJuiceRelay`, `TestBenchmarkAdapters` (`juice_relay` < 350 ms) |
