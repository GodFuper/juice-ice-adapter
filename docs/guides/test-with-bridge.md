# Test code that uses Bridge

Run [`Bridge`](../reference.md#bridge) synchronously inside a test without spawning background threads or leaking listening sockets.

This guide assumes [Bridge](../learn.md#bridge) and [JSON-RPC](../learn.md#json-rpc).

## 1. Bind ephemeral ports once

Call [`Bridge::Listen`](../reference.md#bridge) once with `rpcPort = 0` and `gpgnetPort = 0`. Do not call `Run()` afterward, because `Run()` calls `Listen()` a second time and binds new ports.

```cpp
#include "bridge/Bridge.h"

int main()
{
  native_ice::bridge::BridgeOptions opt;
  opt.id = 1;
  opt.login = "TestUser";
  opt.rpcPort = 0;
  opt.gpgnetPort = 0;

  native_ice::bridge::Logger log("");
  native_ice::bridge::Bridge bridge(opt, log);
  if (!bridge.Listen()) {
    return 1;
  }

  const auto rpcPort = bridge.RpcPort();
  const auto gpgnetPort = bridge.GpgnetPort();
  if (rpcPort == 0 || gpgnetPort == 0) {
    return 1;
  }
  return 0;
}
```

## 2. Pump events with `PollOnce`

Drive the [Bridge](../learn.md#bridge) event loop deterministically with [`Bridge::PollOnce`](../reference.md#bridge) until your test condition or [`Bridge::IsStopped`](../reference.md#bridge) is satisfied.

```cpp
#include "bridge/Bridge.h"

int main()
{
  native_ice::bridge::BridgeOptions opt;
  opt.id = 1;
  opt.login = "TestUser";

  native_ice::bridge::Logger log("");
  native_ice::bridge::Bridge bridge(opt, log);
  if (!bridge.Listen()) {
    return 1;
  }

  bridge.RequestStop();
  bridge.PollOnce();
  return bridge.IsStopped() ? 0 : 1;
}
```

## Complete example

<details>
<summary>Full synchronous test harness using BridgeOptions, Logger, and Bridge</summary>

```cpp
#include "bridge/Bridge.h"

int main()
{
  native_ice::bridge::BridgeOptions opt;
  opt.id = 1;
  opt.login = "TestUser";
  opt.rpcPort = 0;
  opt.gpgnetPort = 0;

  native_ice::bridge::Logger log("");
  native_ice::bridge::Bridge bridge(opt, log);
  if (!bridge.Listen()) {
    return 1;
  }

  for (int step = 0; step < 5 && !bridge.IsStopped(); ++step) {
    bridge.PollOnce();
    if (step == 2) {
      bridge.RequestStop();
    }
  }
  return bridge.IsStopped() ? 0 : 1;
}
```

</details>
