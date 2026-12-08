# Telemetry and Log Analysis of E2E Runs (`juice-ice-adapter` vs `faf-ice-adapter.jar`)

> **Historical snapshot**: the report below reflects early runs prior to changing the default `--duplicate-ms` to `-1` and prior to fixing `ImpairProxy` candidate rewriting for `jar`'s JSON-encoded string `onIceMsg` payloads. For up-to-date summaries, use [`cmd/report`](cmd/report/main.go) and [`docs/guides/e2e-and-telemetry.md`](../../docs/guides/e2e-and-telemetry.md).

This report is compiled from artifacts in [`tests/e2e/results/`](results/):
- [`CompatJuiceJuiceDirect.jsonl`](results/CompatJuiceJuiceDirect.jsonl)
- [`CompatJuiceJuiceRelay.jsonl`](results/CompatJuiceJuiceRelay.jsonl)
- [`CompatJarJuiceDirect.jsonl`](results/CompatJarJuiceDirect.jsonl)
- [`CompatJarJuiceRelay.jsonl`](results/CompatJarJuiceRelay.jsonl)
- [`RealGameJarVsJuice.jsonl`](results/RealGameJarVsJuice.jsonl)
- [`realgame-1-jar.log`](results/realgame-1-jar.log)
- [`realgame-2-juice.log`](results/realgame-2-juice.log)

---

## 1. Summary Table of Runs

> **Metric notes:**
> - In `Compat*` scenarios (`compat_test.go`), `t_ms` is measured from test start until `summary` is written, **including 5,000 ms** of steady UDP traffic hold after both `FakeGame` instances reach `Launching`. Thus, net link-establishment time is `t_ms − 5,000 ms`.
> - `AvgRtt` in `udp_metrics` is stored in **nanoseconds** (`time.Duration`), while `a_avg_rtt_us` / `b_avg_rtt_us` in `summary` are in **microseconds**.
> - `prelink` packets are computed as `Sent − Acked` (pings sent at ~100 ms intervals before the first `A` reply arrives; on the first ack, `FakeGame` sets `Up = true` and clears older `inflight` entries so they are not counted as `Lost`).

| Scenario | Adapters (`uid=1` ↔ `uid=2`) | Mode (`force_relay`) | Total `t_ms`, ms | Link setup (`t_ms - 5000`), ms | `Sent` (P1 / P2) | `Acked` (P1 / P2) | `Lost` (P1 / P2) | `Heard` (P1 / P2) | `prelink` (`Sent - Acked`) | Avg RTT, µs (ms) |
|---|---|---|---:|---:|---:|---:|---:|---:|---:|---|
| `CompatJuiceJuiceDirect` | `juice` ↔ `juice` | Direct (`false`) | 5,879 | 879 | 52 / 51 | 51 / 51 | 0 / 0 | 51 / 52 | **1 / 0** | P1: **165 µs** (0.165 ms)<br>P2: **109 µs** (0.109 ms) |
| `CompatJuiceJuiceRelay` | `juice` ↔ `juice` | Relay (`true`) | 6,072 | 1,072 | 53 / 53 | 51 / 51 | 0 / 0 | 52 / 51 | **2 / 2** | P1: **129 µs** (0.130 ms)<br>P2: **226 µs** (0.227 ms) |
| `CompatJarJuiceDirect` | `jar` ↔ `juice` | Direct (`false`) | 19,246 | 14,246 | 178 / 178 | 51 / 51 | 0 / 0 | 51 / 109 | **127 / 127** | P1: **815 µs** (0.815 ms)<br>P2: **1,015 µs** (1.016 ms) |
| `CompatJarJuiceRelay` | `jar` ↔ `juice` | Relay (`true`) | 19,304 | 14,304 | 179 / 178 | 51 / 51 | 0 / 0 | 51 / 108 | **128 / 127** | P1: **1,759 µs** (1.760 ms)<br>P2: **2,032 µs** (2.033 ms) |
| `RealGameJarVsJuice` | `jar` (`Alpha`) ↔ `juice` (`Bravo`) | Real game (`main_x64.exe`), Direct | 41,428 | ~14,227–14,337 (to `connected`/`EstablishedPeer`), 21,274–21,300 (to `Launching`) | — | — | 0 desyncs | — | — | Simulation: 10 s (`Game time: 00:00:10`, `Session time: 00:00:31`), `hold_seconds: 20` |

---

## 2. Comparing `juice` ↔ `juice` and `jar` ↔ `juice` (`direct` and `--force-relay`)

### 2.1. Link-Establishment Time (~5.9–6.1 s vs ~19.2–19.3 s)

1. **Total duration and time-to-link:**
   - The `juice ↔ juice` pair finishes in **5,879 ms** (`direct`) and **6,072 ms** (`--force-relay`). Subtracting the 5,000 ms traffic hold phase, the link is established in **~0.88 s** (`direct`) and **~1.07 s** (`relay`).
   - The `jar ↔ juice` pair finishes in **19,246 ms** (`direct`) and **19,304 ms** (`--force-relay`). Subtracting the 5,000 ms hold phase, link establishment takes **~14.25–14.30 s** — **~13.3–16.2× slower** in connection setup (and **~3.2× slower** in total test runtime).

2. **Cause of delay in `faf-ice-adapter.jar` (`prelink` ~127–128 packets with `Acked = 51`):**
   - In `CompatJarJuiceDirect` and `CompatJarJuiceRelay`, both `FakeGame` instances send **178–179** UDP pings, but only **51** are acknowledged (exactly 5 s × ~10 pps after the link comes up). The `Sent − Acked = 127–128` difference corresponds to **~12.7–12.8 seconds** spent waiting in `prelink` before the ICE channel becomes `Up = true`.
   - `status` snapshots in `RealGameJarVsJuice.jsonl` confirm why: `jar` (`uid=1`) reports `ice_servers_size = 3`, whereas `juice` (`uid=2`) has `0`. The Java adapter (`ice4j`) probes **3 built-in public STUN servers** by default (and/or waits for their timeouts/candidate gathering), stepping through `new -> awaitingCandidates -> disconnected -> gathering -> connected`. Until `ice4j` finishes gathering and switches to a working candidate pair, bidirectional UDP traffic does not flow.
   - Notable `Heard` asymmetry: in both `jar ↔ juice` runs, the `juice` side (`uid=2`) received **`109` (`direct`) / `108` (`relay`)** packets, while `jar` (`uid=1`) received exactly **`51`**. `juice` starts receiving UDP packets from `jar` earlier (at ~5.7–5.8 s), but the reverse path through `jar` (or `EstablishedPeer`/route registration) only becomes bidirectional after `jar` completes its state transition, at which point both sides record `51` `Acked` over the 5-second window.
   - By comparison, in `juice ↔ juice` (`CompatJuiceJuiceDirect` / `Relay`), `prelink` is only **0–2 packets** (~0–200 ms), as `libjuice` gathers `host` (or local TURN in `--force-relay`) candidates immediately without waiting on external STUN servers.

### 2.2. RTT Comparison (~0.11–0.23 ms vs ~0.82–2.03 ms)

| RTT Metric | `juice ↔ juice` (Direct) | `jar ↔ juice` (Direct) | Ratio (`jar` / `juice`) | `juice ↔ juice` (Relay) | `jar ↔ juice` (Relay) | Ratio (`jar` / `juice`) |
|---|---:|---:|---:|---:|---:|---:|
| P1 (`uid=1`) `AvgRtt` | 165.001 µs (0.165 ms) | 815.082 µs (0.815 ms) | **4.94×** | 129.537 µs (0.130 ms) | 1,759.590 µs (1.760 ms) | **13.58×** |
| P2 (`uid=2`) `AvgRtt` | 109.180 µs (0.109 ms) | 1,015.649 µs (1.016 ms) | **9.30×** | 226.701 µs (0.227 ms) | 2,032.639 µs (2.033 ms) | **8.97×** |

- **Direct mode:** average loopback RTT for `juice ↔ juice` is **0.109–0.165 ms**, whereas having `faf-ice-adapter.jar` in the path raises RTT to **0.815–1.016 ms** (**5–9× higher**).
- **Relay mode (`--force-relay`):** the local TURN server adds overhead to both setups, yet `juice ↔ juice` stays at **0.130–0.227 ms**, while `jar ↔ juice` climbs to **1.760–2.033 ms** (**9–13.6× higher**).
- The native C++ data plane in `juice-ice-adapter` (`libjuice` + direct UDP forwarding) introduces virtually no latency even through local TURN, unlike JVM + `ice4j` + Java NIO/stream packet handling in `jar`.

---

## 3. Detailed Timeline of the Real Match `RealGameJarVsJuice`

Two real `main_x64.exe` clients participate (map `SCMP_009`):
- **Player 1 (`uid=1`, `Alpha`)**: `faf-ice-adapter.jar` (`version: SNAPSHOT`, `rpc_port: 51407`, `gpgnet_port: 51408`, `lobby_port: 39753`, `ice_servers_size: 3`).
- **Player 2 (`uid=2`, `Bravo`)**: `juice-ice-adapter` (`rpc_port: 51416`, `gpgnet_port: 51417`, `lobby_port: 56960`, `ice_servers_size: 0`, `force_relay: false`).

### 3.1. Key Event Timeline (`RealGameJarVsJuice.jsonl`)

| `t_ms`, ms | Player / Adapter | Event Kind | Details and Values |
|---:|---|---|---|
| **1,270** | P1 (`jar`) | `gpgnet` | `GameState: ["Idle"]` |
| **1,331** | P2 (`juice`) | `gpgnet` | `GameState: ["Idle"]` |
| **1,335** | P1 (`jar`) | `gpgnet` | `GameState: ["Lobby"]` (+65 ms from `Idle`) |
| **1,344** | P2 (`juice`) | `gpgnet` | `GameState: ["Lobby"]` (+13 ms from `Idle`) |
| **1,534** | P1 (`jar`) | `gpgnet` | `LaunchStatus: ["Hosting"]` |
| **1,542** | P1 (`jar`) | `gpgnet` | `LaunchStatus: ["Missing local peers"]` (1st of 7 messages) |
| **1,573** | P2 (`juice`) | `ice_state` | `[2, 1, "New"]` → `[2, 1, "Checking"]` |
| **1,714** | P1 / P2 | `status` | `jar`: `state="new"`, `connected=false`; `juice`: `state="Checking"`, `connected=false` |
| **3,039** | P2 (`juice`) | `ice_state` / `connected` | `ice_state: "Connected"` → `connected: true (remote=1)` → `ice_state: "Completed"` (initial link in **1,466 ms** from `Checking`) |
| **3,542 – 13,570** | P1 (`jar`) | `gpgnet` | Repeated `LaunchStatus: ["Missing local peers"]` every ~2 s (`3542`, `5548`, `7554`, `9560`, `11565`, `13570` ms — 7 times total) |
| **3,729** | P1 (`jar`) | `status` | `jar`: `state="awaitingCandidates"`, `connected=false`; `juice`: `state="Completed"`, `connected=true` |
| **8,026** | P1 (`jar`) | `connected` | `connected: false (remote=2)` |
| **9,777** | P1 (`jar`) | `status` | `jar`: `state="disconnected"`, `connected=false` |
| **13,808** | P1 (`jar`) | `status` | `jar`: `state="gathering"`, `connected=false` |
| **14,161** | P2 (`juice`) | `connected` / `ice_state` | Reset on ICE update from `jar`: `connected: false` → `ice_state: "New"` → `ice_state: "Checking"` |
| **14,166** | P2 (`juice`) | `ice_state` / `connected` | `ice_state: "Connected"`, `connected: true (remote=1)` (**5 ms** from `Checking`) |
| **14,182** | P2 (`juice`) | `ice_state` | `ice_state: "Completed"` |
| **14,227** | P1 (`jar`) | `connected` | `connected: true (remote=2)` |
| **14,304** | P2 (`juice`) | `gpgnet` | `EstablishedPeer: ["1"]` |
| **14,309** | P1 (`jar`) / P2 (`juice`) | `gpgnet` | `jar`: `PlayerOption` (Team/Army/StartSpot/Faction for uid 1 and 2); `juice`: `LaunchStatus: ["Ready"]` |
| **14,337** | P1 (`jar`) | `gpgnet` | `EstablishedPeer: ["2"]` |
| **15,577** | P1 (`jar`) | `gpgnet` | `LaunchStatus: ["Ready"]` (then every ~2 s on both: `16314`, `17582`, `18321`, `19587`, `20326`) |
| **15,826** | P1 (`jar`) | `status` | `state="connected"`, `connected=true`, `loc_cand_type="host"` (`192.168.1.198:6263/udp`), `rem_cand_type="prflx"`, `time_to_connected=-1.0` |
| **21,274** | P1 (`jar`) | `gpgnet` | `GameState: ["Launching"]` |
| **21,300** | P2 (`juice`) | `gpgnet` | `GameState: ["Launching"]` (+26 ms relative to P1) |
| **21,312** | P1 (`jar`) | `gpgnet` | `BottleneckCleared` |
| **21,338** | P2 (`juice`) | `gpgnet` | `BottleneckCleared` (+26 ms relative to P1) |
| **40,000** | P1 / P2 | `status` | Final snapshot: both in `game_state="Launching"`, `connected=true` |
| **41,428** | — | `summary` | `game_a="main_x64.exe"`, `game_b="main_x64.exe"`, `hold_seconds=20`, `launched=true` |

### 3.2. Behavior of `jar` (Player 1) vs `juice` (Player 2) in the Same Match

1. **Connection phase asymmetry (~14.2 s wait on `jar`):**
   - `juice` (`Bravo`) entered `Checking` at **1,573 ms** and first reached `Completed` at **3,039 ms** (~1.47 s).
   - `jar` (`Alpha`), probing three external STUN servers (`ice_servers_size: 3`), stalled for **~12.5 seconds** through `new (1714)` → `awaitingCandidates (3729)` → `connected=false (8026)` → `disconnected (9777)` → `gathering (13808)`. Throughout this window, `Alpha` emitted `LaunchStatus: Missing local peers` (7 times).
   - Once `jar` initiated/updated its ICE session around **13,808–14,161 ms**, `juice` cleanly reset (`14,161 ms`: `connected=false`, `New -> Checking`), re-established `Connected` in **5 ms** (`14,166 ms`), and reached `Completed` at `14,182 ms`. Immediately afterward (`14,227 ms`), `jar` reported `connected=true` with candidate pair `host (192.168.1.198:6263/udp)` ↔ `prflx`.

2. **Lobby synchronization and simulation launch ([`realgame-1-jar.log`](results/realgame-1-jar.log) and [`realgame-2-juice.log`](results/realgame-2-juice.log)):**
   - Both `main_x64.exe` processes bound their game UDP sockets and connected via local adapter proxy ports:
     - `Alpha` (`jar`): `CreateLobby UDP 39753 Alpha 1` (line 817), `ConnectToPeer 127.0.0.1:56961 Bravo 2` (line 843), `LOBBY: "Bravo" [User:56961, uid=2] has established connections to: 1` (line 922), `GpgNetSend EstablishedPeer 2` (line 923).
     - `Bravo` (`juice`): `CreateLobby UDP 56960 Bravo 2` (line 817), `JoinGame 127.0.0.1:56962 false Alpha 1` (line 827), `LOBBY: "Alpha" [User:56962, uid=1] has established connections to: 2` (line 841), `GpgNetSend EstablishedPeer 1` (line 842).
   - From `EstablishedPeer` (`14,304 / 14,337 ms`) to synchronous `GameState: Launching` (`21,274 / 21,300 ms`) took **~6.97 s** (player options, `LaunchStatus: Ready` exchange, and map load).
   - Both clients ran **10 seconds of live simulation** (`Session time: 00:00:31`, `Game time: 00:00:10`, Heap `199.2M` on P1 and `198.6M` on P2) with zero desyncs (`sim_DesyncDump` never triggered) and zero disconnects.
   - The only shutdown discrepancy: at the end of [`realgame-1-jar.log`](results/realgame-1-jar.log#L2134) (line 2134), `Alpha` logged:
     `warning: GPGNET: Ignoring unknown gpg.net command "ConnectionShutdown".`
     (on `quit` / `jar` shutdown), whereas [`realgame-2-juice.log`](results/realgame-2-juice.log) had no such warning.

---

## 4. Visualization and Potential Improvements

### 4.1. Suggested Charts from `.jsonl`

1. **State Swimlane / Gantt Timeline for `RealGameJarVsJuice.jsonl`:**
   - Two lanes: `uid=1 (jar)` and `uid=2 (juice)` along `t_ms` (0–42,000 ms).
   - Colored bars for `GameState` (`Idle`, `Lobby`, `Launching`) and `ice_state` (`New`, `Checking`, `Connected`, `Completed` for `juice`; `new`, `awaitingCandidates`, `disconnected`, `gathering`, `connected` from `status` for `jar`).
   - Point markers for `LaunchStatus` (`Missing local peers` vs `Ready`), `connected=true/false`, `EstablishedPeer`, and `BottleneckCleared`. This highlights `jar`'s 12.5-second stall and `juice`'s 5 ms reconnect at `14,161 ms`.

2. **Grouped Bar Chart for `Compat*` Scenarios:**
   - **Chart 1 (Link setup latency):** split `t_ms` into connection setup (`t_ms − 5000 ms`) and hold (`5000 ms`) across all 4 scenarios (`Juice↔Juice Direct/Relay`, `Jar↔Juice Direct/Relay`).
   - **Chart 2 (RTT and `prelink` packets):** `AvgRtt` (µs/ms, log or dual scale) and `prelink` packet count (`Sent − Acked`) for P1 and P2.

3. **`Heard` vs `Sent` Link-Asymmetry Chart:**
   - Compare `Heard` counts (`109` vs `51` in `CompatJarJuiceDirect`, `108` vs `51` in `Relay`) against symmetric `51–52` in `CompatJuiceJuice*`.

### 4.2. Potential Test and Adapter Enhancements

1. **`ice_servers` configuration in `CompatJarJuice*` and `RealGameJarVsJuice`:**
   - For deterministic local regression runs, passing `setIceServers([])` (or local STUN/TURN) to `jar` isolates pure data-plane performance from external STUN timeouts. Keeping default servers, on the other hand, serves as a **realistic benchmark** showing `juice`'s advantage (~0.9 s vs ~14.2 s).
2. **Expanded telemetry in `Compat*` and `RealGame`:**
   - `Compat*` currently writes final `udp_metrics` and `summary`; recording intermediate `ice_state`, `connected`, `gpgnet`, and exact first-`Ack` `t_ms` (`Up=true`) allows plotting RTT over time and separating ICE gathering from UDP warmup.
   - Logging proxy packet/byte counters in `RealGameJarVsJuice` helps monitor real-game (`main_x64.exe`) traffic.
3. **Eliminating `time_to_connected: -1.0` and `ConnectionShutdown` in `jar`:**
   - `Ignoring unknown gpg.net command "ConnectionShutdown"` in `realgame-1-jar.log` originates from `faf-ice-adapter.jar` shutdown; `juice-ice-adapter` does not emit it.
   - Adding `loc_cand_addr`, `rem_cand_addr`, `loc_cand_type`, `rem_cand_type`, and `time_to_connected` to `juice-ice-adapter`'s `status` response (matching `jar`) would allow automated verification of selected candidate pairs (`host` / `srflx` / `prflx` / `relay`) in E2E reports.

---

## 5. Three-Way Benchmark (`Benchmark3Way.jsonl`: `juice` vs `faf-netbridge` vs `jar`)

`TestBenchmarkAdapters` run (`JUICE_BENCH=1`, 5 s hold, embedded `pion/turn` for relay, 0 packet loss across all runs):

| Scenario | Binary | RSS (A / B) | RPC Ready (A / B) | Link (`Lobby -> Launching`) | AvgRtt (A->B / B->A) |
|---|---|---:|---:|---:|---:|
| `juice_direct` | `660 KB` | `5,500 / 5,508 KB` | `112 / 107 ms` | `150 ms` | `10.9 / 11.2 µs` |
| `juice_relay` | `660 KB` | `5,592 / 5,552 KB` | `111 / 108 ms` | `700 ms` | `44.0 / 37.8 µs` |
| `netbridge_direct` | `2.50 MB` | `8,188 / 7,672 KB` | `822 / 111 ms` | `149 ms` | `19.8 / 30.5 µs` |
| `netbridge_relay` | `2.50 MB` | `7,696 / 7,696 KB` | `118 / 111 ms` | `248 ms` | `19.6 / 257.0 µs` |
| `jar_direct` | `26.0 MB` + JRE/JavaFX | `224,260 / 240,032 KB` | `522 / 612 ms` | `3,200 ms` | `95.2 / 84.6 ms` |
| `jar_relay` | `26.0 MB` + JRE/JavaFX | `231,480 / 241,816 KB` | `614 / 613 ms` | `3,066 ms` | `98.8 / 81.3 ms` |

### Key Efficiency Takeaways
- **`juice-ice-adapter` vs `faf-ice-adapter.jar`**: ~40× smaller binary, ~42× less RAM, ~5× faster RPC startup, ~21× faster Direct link setup, and ~11 µs local data-plane overhead vs ~85–95 ms.
- **`juice-ice-adapter` vs `faf-netbridge`**: parity on data-plane latency and Direct link setup (`150 ms`), while `juice-ice-adapter` is 3.9× smaller on disk and ~30% lighter in RAM; `faf-netbridge` establishes relay faster (`248 ms` vs `700 ms`) and includes additional delivery modes (`--duplicate-ms`, `--redundancy`, `--webrtc`).

---

## 6. `--duplicate-ms 20` Effectiveness Under Packet Loss

1. **`TestDuplicateMsReducesLoss` (`FakeGame`, `ImpairProxy`: 40 ms ± 10 ms, 10% loss, 8 s):**
   - **Without `--duplicate-ms`:** `A->B (acked=63, lost=16)`, `B->A (acked=67, lost=11)` — **27 lost**.
   - **With `--duplicate-ms 20`:** `A->B (acked=79, lost=0)`, `B->A (acked=77, lost=2)` — **2 lost** (**13.5×** loss reduction).
2. **`TestRealGameJuiceDuplicateMsUnderLoss` (`main_x64.exe` ↔ `main_x64.exe`, `ImpairProxy`: 50 ms ± 15 ms, 5% loss, 15 s):**
   - Both clients running `juice-ice-adapter --duplicate-ms 20` progressed through `Idle` → `Lobby` → `Launching` and completed simulation on `SCMP_009` with zero desyncs and zero disconnects (`PASS`, `23.91s`).
3. **Environment limitation:** retail 32-bit `ForgedAlliance.exe` fails to create a D3D9 device in non-interactive background agent sessions (`DeviceD3D9.cpp(189)`), so retail engine runs (`FAF_GAME_EXE` / `FAF_GAME_EXE_B`) require an interactive Windows desktop session.
