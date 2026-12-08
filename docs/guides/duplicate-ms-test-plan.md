# `--duplicate-ms` Effectiveness Evaluation Plan

> [!NOTE]
> **Flag status**: starting with the current release, `--duplicate-ms` is **disabled by default (`-1`)** because the updated game engine already implements its own gated mechanism (`net_DuplicateGapMs = 20`, `net_DuplicateLossySeconds = 10`) and duplicating packets in the adapter at the same time would result in `4×` traffic. The flag remains available as an opt-in (`--duplicate-ms 20`) when playing with older `ForgedAlliance.exe` builds.

Detailed test plan for quantitatively and qualitatively evaluating `--duplicate-ms` (optional `0..500` ms on direct ICE connections, automatically skipped on TURN `relay`), tied to the implementation in [`Bridge.h`](../../src/bridge/Bridge.h), [`Bridge.cpp`](../../src/bridge/Bridge.cpp), [`PeerSession.cpp`](../../src/bridge/PeerSession.cpp), [`IceAgent.cpp`](../../src/netlink/IceAgent.cpp), and the [`tests/e2e/`](../../tests/e2e/impair_test.go) suite.

---

## 1. `--duplicate-ms` Mechanics in the Current Implementation

- **Parameters and defaults** (`BridgeOptions::duplicateMs` in [`Bridge.h`](../../src/bridge/Bridge.h), `ParseBridgeArgs` in [`Bridge.cpp`](../../src/bridge/Bridge.cpp)):
  - Default: `duplicateMs = -1` (disabled).
  - `"off"` or `< 0` → `-1` (disabled); values `> 500` are clamped to `500` ms.
- **Delayed duplicate transmission** (`PeerSession::PollUdpToIce` and `PeerSession::Tick` in [`PeerSession.cpp`](../../src/bridge/PeerSession.cpp)):
  - When `mDuplicateMs == 0`, the duplicate `'d'` packet is sent immediately (`agent->Send` twice back-to-back).
  - When `mDuplicateMs > 0`, the duplicate is queued in `mPendingDuplicates` (capped at `256` packets) and flushed in `Tick()` once `sendAt <= now` (`poll`/`WSAPoll` step in `Bridge::Run` is `2` ms, with `timeBeginPeriod(1)` on Windows).
  - Incoming duplicates in `OnIceData` are forwarded to the game UDP socket (`mUdp`), where `seq`-based deduplication is performed by the Forged Alliance engine (and `FakeGame`).
- **Auto-skip on TURN `relay`** (`PeerSession::Tick` in [`PeerSession.cpp`](../../src/bridge/PeerSession.cpp), `IceAgent::IsUsingRelay` in [`IceAgent.cpp`](../../src/netlink/IceAgent.cpp)):
  - Upon transitioning to `Connected`/`Completed`, `mUsingRelay = mForceRelay || (agent && agent->IsUsingRelay())` is evaluated (checking for `"typ relay"` in `juice_get_selected_candidates`).
  - If `relay` is selected, duplication is skipped and `mPendingDuplicates` is cleared.

---

## 2. Test Scenario Matrix

Runs execute through `ImpairProxy` ([`impair_proxy.go`](../../tests/e2e/impair_proxy.go)) for `FakeGame` (fast reproducible 30–60 s series per point) and real `ForgedAlliance.exe` clients ([`realgame_test.go`](../../tests/e2e/realgame_test.go)).

### 2.1. Network Profiles (P2P Direct via `ImpairProxy`)

| Profile | Latency / Jitter | Loss | Purpose |
|---|---|---|---|
| **Baseline (clean channel)** | `20 ms / ±2 ms` | `0%` | Measure pure RTT/pps/bandwidth overhead with no packet loss |
| **Light loss** | `40 ms / ±10 ms` | `1%` | Evaluate RTT tail reduction (p95/p99) and occasional micro-freezes |
| **Moderate loss** | `50 ms / ±15 ms` | `3%` | Typical degraded Wi-Fi / LTE link |
| **Elevated loss** | `50 ms / ±20 ms` | `5%` | Primary operating scenario (extending `TestImpairLossAndJitter`) |
| **High loss** | `40 ms / ±10 ms` | `10%` | Stress scenario (`TestDuplicateMsReducesLoss`) |
| **Burst loss (Gilbert–Elliott)** | `40 ms / ±10 ms` | Mean burst `10 ms` (1–2 pkts) and `40 ms` (3–5 pkts) | Threshold check: `20 ms` should survive short bursts (`10 ms`), but not long outages (`40 ms`) |
| **Heavy jitter + reordering** | `60 ms / ±40 ms` | `2%` | Verify interaction with `mPendingDuplicates` queue (cap `256`) |

> **Implementation note**: `ImpairProxy` implements uniform `Loss`, `Latency`/`Jitter`, a 2-state Gilbert–Elliott burst-loss model (`BurstMeanLen`), uplink bandwidth cap (`BandwidthKbps`), deterministic seeding (`SetSeed`), and atomic `Stats()` counters.

### 2.2. Topology and Load

1. **1v1 (2 peers)**: standard `FakeGame` load + synthetic stream simulating active FA combat (50–100 pps each way, 120–400 byte packets).
2. **Multi-peer 4v4 (8-peer full-mesh, 7 `PeerSession` instances per adapter)**:
   - Overhead scaling check: each adapter sends up to `7 * 2 * pps`.
   - `mPendingDuplicates` queue check (`256`-packet cap per session) and impact on `Bridge::PollOnce()` under high `PollUdpToIce()` / `Tick()` rates.

### 2.3. P2P Direct vs TURN `relay` (Auto-Skip Verification)

1. **Explicit `--force-relay` + `--duplicate-ms 20`**: verify that through `StartLocalTurnServer` ([`compat_test.go`](../../tests/e2e/compat_test.go)) only single packets are transmitted (proxy/TURN duplication factor `== 1.0x`).
2. **Implicit `relay` without `--force-relay`**: P2P candidates blocked by firewall/proxy so `libjuice` selects `typ relay` → verify `IceAgent::IsUsingRelay()` returns `true` and duplication turns off automatically.

---

## 3. Configuration and Engine Combination Matrix

### 3.1. `--duplicate-ms` Sweep

For each key profile (`0%`, `1%`, `3%`, `5%`, `10%`, `burst-10ms`, `burst-40ms`), run 4 adapter configurations:
- `--duplicate-ms -1` (off, default baseline)
- `--duplicate-ms 10`
- `--duplicate-ms 20`
- `--duplicate-ms 40`

*(Optionally `--duplicate-ms 0` on the burst profile to confirm the benefit of a `> 0` delay over immediate back-to-back duplication).*

### 3.2. Engine (`ForgedAlliance.exe`) and Adapter Combinations

Using `FAF_GAME_EXE` and `FAF_GAME_EXE_B` in [`realgame_test.go`](../../tests/e2e/realgame_test.go):
1. **Retail ↔ Retail**: `juice (dup=off)` vs `juice (dup=20)` under `5%` loss (extend `TestRealGameJuiceDuplicateMsUnderLoss` with a paired `-1` baseline run).
2. **Retail ↔ New (rebuilt)**: verify duplicated `'d'` packets do not cause deduplication or frame-ordering issues across two FA network stack versions.
3. **New ↔ New**: measure on the updated engine.
4. **Cross-compatibility `faf-ice-adapter.jar` ↔ `juice-ice-adapter (--duplicate-ms 20)`** under `5%` loss: verify the Java adapter and retail game cleanly accept duplicates from `juice`.

---

## 4. Quantitative Metrics and Telemetry (`tests/e2e` + JSONL)

All runs write events to `<JUICE_METRICS_DIR>/<scenario>.jsonl` via `MetricsRecorder` ([`metrics.go`](../../tests/e2e/metrics.go)).

### 4.1. `FakeGame` and `ImpairProxy` Metrics

![E2E Summary Chart](e2e-summary.svg)

| Metric | Formula / Source | Status in `tests/e2e` |
|---|---|---|
| **Effective Loss (%)** | `Lost / (Acked + Lost) * 100%` from `PeerMetrics` ([`fakegame.go`](../../tests/e2e/fakegame.go)) | Implemented (`summary` JSONL + `cmd/report`) |
| **Theoretical vs actual RTT loss** | Under independent loss $p$: $p_{\text{RTT}} = 1 - (1 - p^2)^2 \approx 2p^2$ ($5\% \to 0.5\%$, $10\% \to 1.99\%$) | Compared via [`cmd/report`](../../tests/e2e/cmd/report/main.go) |
| **RTT (p50 / p95 / p99 / Max)** | Per-ping RTT measurements in `FakeGame` (`P50Rtt`, `P95Rtt`, `P99Rtt`, `MaxRtt`) | Implemented |
| **Freezes and pauses (`FakeGame`)** | `Frozen` (total stall exceeding ping interval) and `Pauses` (gaps $\ge 150$ ms) | Implemented |
| **pps and byte overhead** | `PktsIn`, `PktsOut`, `PktsDropped`, `BytesIn`, `BytesOut` from `ImpairProxy.Stats()` | Implemented |

### 4.2. Real-Game Metrics (`ForgedAlliance.exe`)

From game logs (`logA`, `logB` in `realgame_test.go`) and RPC `status` snapshots (every 2 s in JSONL):
- **Lockstep freeze frequency**: count of simulation stall warnings/events in FA logs over a fixed interval (60–120 s).
- **Freeze duration**: total simulation stall time and maximum single pause.
- **Session stability**: `0` occurrences of `LOBBY: lost connection`, `we've been ejected`, `DESYNC`, and no spurious ICE restarts up to 10% loss.

---

## 5. Effectiveness Criteria (Decision Matrix)

`--duplicate-ms 20` is considered effective relative to `--duplicate-ms -1` if the following thresholds hold:

### When `--duplicate-ms 20` delivers a confirmed win
1. **3–10% random loss and short bursts (≤ 15 ms)**:
   - **Effective Loss** reduced by at least **5–10×** (`5%` → `< 0.5%`, `10%` → `< 1.5%`).
   - **RTT p99** and **lockstep freezes in `ForgedAlliance.exe`** reduced by at least **50%**.
   - In 4v4 at 10% loss, `20` ms outperforms `10` ms on micro-bursts (10–15 ms) without adding the latency tail of `40` ms.

### When the overhead is not justified (boundaries of applicability)
1. **Clean channel (0% loss)**:
   - Zero loss improvement (`0%` vs `0%`), while **traffic and pps increase by exactly 2.0×**.
   - *Acceptability condition*: FA's absolute traffic is modest (typically 10–50 KB/s per peer), so 2× pps is acceptable on P2P as long as `mPendingDuplicates` (`256`) does not overflow and `RTT p99` does not grow `> 5 ms` in 4v4.
2. **TURN `relay`**:
   - Doubling bandwidth through a relay server multiplies server load; pass criterion is **strict auto-skip** (`duplicate_factor == 1.0x`).
3. **Long burst losses (> 30–40 ms) or high loss (> 15–20%)**:
   - The duplicate at `20` ms lands in the same outage as the original, yielding minimal delivery gain at 2× bandwidth cost.

---

## 6. Execution Plan

1. **Extend `tests/e2e/` telemetry**: add packet/byte counters to `ImpairProxy`, burst-loss modeling, and `p50`/`p95`/`p99` RTT calculation in `FakeGame` + export to `MetricsRecorder`.
2. **Automated `FakeGame` matrix run** (fixed `rng` seed): capture curves for `off / 10 / 20 / 40` ms across all loss levels (0/1/3/5/10% + burst) for 1v1 and 4v4, plus the TURN `relay` auto-skip test.
3. **Comparative `ForgedAlliance.exe` run** (`retail <-> retail`, `retail <-> new`, `new <-> new`, and `jar <-> juice`) at 5% loss: compare lockstep freeze frequency and match stability.
4. **Final JSONL report**: compile `Effective Loss`, `RTT p50/p95/p99`, and `pps overhead` tables and confirm (or tune) the `20` ms recommendation.
