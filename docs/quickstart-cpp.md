# Quick start: C++ Core

Embed `native_ice_core` in a C++20 program to run a [Bridge](learn.md#bridge) in-process.

This guide assumes no prior reading.

## 1. Link `native_ice_core`

Add `juice-ice-adapter` to your `CMakeLists.txt` and link `native_ice_core`:

```cmake
target_link_libraries(my_app PRIVATE native_ice_core)
```

## 2. Construct and start the Bridge

Configure [`BridgeOptions`](reference.md#bridgeoptions), create a [`Logger`](reference.md#logger), and call [`Bridge::Listen`](reference.md#bridge) on [`Bridge`](reference.md#bridge):

```cpp
#include "bridge/Bridge.h"

int main()
{
  native_ice::bridge::BridgeOptions opt;
  opt.id = 1001;
  opt.login = "Alice";
  opt.rpcPort = 0;    // Bind an ephemeral TCP port
  opt.gpgnetPort = 0; // Bind an ephemeral TCP port

  native_ice::bridge::Logger log("");
  native_ice::bridge::Bridge bridge(opt, log);
  if (!bridge.Listen()) {
    return 1;
  }

  bridge.PollOnce();
  bridge.RequestStop();
  return bridge.IsStopped() ? 0 : 1;
}
```

## Complete example

<details>
<summary>Full C++20 program using BridgeOptions, Logger, and Bridge</summary>

```cpp
#include "bridge/Bridge.h"

int main()
{
  native_ice::bridge::BridgeOptions opt;
  opt.id = 1001;
  opt.login = "Alice";
  opt.rpcPort = 0;
  opt.gpgnetPort = 0;

  native_ice::bridge::Logger log("");
  native_ice::bridge::Bridge bridge(opt, log);
  if (!bridge.Listen()) {
    return 1;
  }

  while (!bridge.IsStopped()) {
    bridge.PollOnce();
    bridge.RequestStop();
  }
  return 0;
}
```

</details>
