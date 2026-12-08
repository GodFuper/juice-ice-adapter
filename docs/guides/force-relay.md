# Force TURN relay connections

Restrict [Peer Sessions](../learn.md#peer-session) to TURN relay **Candidates** when direct peer-to-peer UDP is blocked or must be hidden.

This guide assumes [Bridge](../learn.md#bridge), [JSON-RPC](../learn.md#json-rpc), and [Signalling](../learn.md#signalling).

## 1. Enable Force Relay

Pass [`--force-relay`](../reference.md#--force-relay) on the command line, or set `forceRelay = true` in [`BridgeOptions`](../reference.md#bridgeoptions).

```powershell
.\build\windows-x64-release\Release\juice-ice-adapter.exe `
  --id 1001 `
  --login "Alice" `
  --rpc-port 7236 `
  --gpgnet-port 7237 `
  --force-relay
```

## 2. Configure TURN servers

Send [`setIceServers`](../reference.md#seticeservers) over [JSON-RPC](../learn.md#json-rpc) before calling [`connectToPeer`](../reference.md#connecttopeer), or pass [`IceServerConfig`](../reference.md#iceserverconfig) directly in C++.

```json
{"jsonrpc":"2.0","id":1,"method":"setIceServers","params":[[{"turnHost":"turn.example.com","turnPort":3478,"turnUsername":"u","turnPassword":"p"}]]}
```

## Complete example

```cpp
#include "netlink/Signal.h"

int main()
{
  const auto servers = native_ice::netlink::ParseIceServersJson(nlohmann::json::array({
    {
      {"turnHost", "turn.example.com"},
      {"turnPort", 3478},
      {"turnUsername", "u"},
      {"turnPassword", "p"}
    }
  }));

  native_ice::netlink::CandidatesMessage msg;
  msg.srcId = 1;
  msg.destId = 2;
  msg.ufrag = "ufrag";
  msg.password = "password123456";
  msg.candidates.push_back({"1", "udp", 100, "192.0.2.1", 5000, "host", 0, "c1", std::nullopt, 0});
  msg.candidates.push_back({"2", "udp", 50, "198.51.100.2", 3478, "relay", 0, "c2", std::string("192.0.2.1"), 5000});

  const std::string sdp = native_ice::netlink::BuildRemoteSdp(msg, /*forceRelay=*/true);
  return (!servers.empty() && sdp.find("typ relay") != std::string::npos && sdp.find("typ host") == std::string::npos) ? 0 : 1;
}
```
