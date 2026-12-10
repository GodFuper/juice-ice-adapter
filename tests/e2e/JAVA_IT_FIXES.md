# `java-ice-adapter` (`integrationTest`) Fixes for `juice-ice-adapter` Compatibility

Recorded from running `FAForever/java-ice-adapter` (branch `experimental/juice-ice-adapter-tests`) against `juice-ice-adapter` (**32/37 passed, 5 failed**).

All 5 remaining failures are not `juice-ice-adapter` bugs, but assertions in `java-ice-adapter`'s test suite coupled to Java-specific implementation details (a JSON key typo and exact jar log strings).

---

## 1. `"gpgpnet"` → `"gpgnet"` Key in `GameReplacedIT`

- **Test:** `GameReplacedIT > secondGameConnectionIsKeptWhenTheFirstIsDropped()`
- **Cause:** `GameReplacedIT.java:51` reads `alice.status().path("gpgpnet").path("connected").asBoolean()` (a historical typo in `java-ice-adapter` with two `p`s). `juice-ice-adapter` emits the correct `"gpgnet"` key.
- **Suggested fix in `java-ice-adapter`:** In `GameReplacedIT` (or via a shared helper in `IceAdapterProcess`/`RpcClient`, similar to existing `status()` and `onIceMsg` helpers), check `"gpgpnet"` and fall back to `"gpgnet"`.

---

## 2. Jar-Specific Log String Assertions (4 Tests)

`juice-ice-adapter` behaves correctly in all 4 scenarios; the tests fail solely on `awaitLog(...)` matching `java-ice-adapter` log messages:

1. `GpgNetHandshakeIT > adapterStopsWhenItsGpgNetPortIsTaken()`
   - **Expected log:** `Couldn't start GPGNetServer`
   - **`juice` behavior:** Exits with code `1` as expected.
   - **Suggested fix:** Assert exit code `!= 0` and/or RPC unavailability without requiring the exact jar log string when `ICE_IT_ADAPTER_BINARY` is set.

2. `MatchLifecycleIT > adapterKeepsTheMatchRunningWhenTheClientConnectionDrops()`
   - **Expected log:** `Lost the connection to the FAF client while the game runs, so the adapter keeps running`
   - **`juice` behavior:** Keeps running after RPC disconnects during `Launching`.
   - **Suggested fix:** Assert `process.isAlive()` and continued game traffic instead of the exact log string.

3. `ReconnectIT > hostReconnectsToAJoinerThatCrashedAndRejoined()`
   - **Expected log:** `Didn't receive any answer to echo requests`
   - **`juice` behavior:** Detects echo timeout, restarts ICE, and reconnects the rejoined player.
   - **Suggested fix:** Assert link down/up events (`awaitDown` / `awaitUp`) and traffic resumption without matching the jar log wording.

4. `SignallingFaultsIT > iceMessageForAPeerThatWasDroppedIsIgnored()`
   - **Expected log:** `Ignored the ICE message from <id>: there is no connection to that player`
   - **`juice` behavior:** Ignores `iceMsg` for the dropped peer; relays remain empty and the process stays alive.
   - **Suggested fix:** Assert `relays().isEmpty()` and `process.isAlive()` (skipping the jar log check when `ICE_IT_ADAPTER_BINARY` is set).
