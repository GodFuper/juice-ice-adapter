# Learn

`juice-ice-adapter` replaces FAF's `java-ice-adapter` with a standalone C++20 binary built on `libjuice`. It solves two problems:

- **NAT traversal**: Forged Alliance sends raw UDP packets to peer IP addresses, which fails behind symmetric NATs and firewalls.
- **Process overhead**: running a JVM alongside the game adds memory footprint and startup latency.

Each concept below builds on the ones before it.

## Bridge

Forged Alliance expects a local TCP control channel from the FAF client, while the FAF client expects a JSON-RPC control channel to coordinate ICE peers. Without a single coordinator, neither side can agree on ports, game state, or peer lifetimes.

The **Bridge** ([`Bridge`](reference.md#bridge)) is the central event loop that owns both TCP servers and every peer connection. You configure it with [`BridgeOptions`](reference.md#bridgeoptions) (or [`ParseBridgeArgs`](reference.md#parsebridgeargs) from CLI flags) and write diagnostics through [`Logger`](reference.md#logger).

<details>
<summary>Example: starting a Bridge and reading its bound ports</summary>

```cpp
#include "bridge/Bridge.h"

int main()
{
  native_ice::bridge::BridgeOptions opt;
  opt.id = 42;
  opt.login = "Player";

  native_ice::bridge::Logger log("");
  native_ice::bridge::Bridge bridge(opt, log);
  if (!bridge.Listen()) {
    return 1;
  }

  const auto rpcPort = bridge.RpcPort();
  const auto gpgnetPort = bridge.GpgnetPort();
  (void)rpcPort;
  (void)gpgnetPort;
  return 0;
}
```

</details>

This unlocks [GPGNet](#gpgnet) and [JSON-RPC](#json-rpc), the two protocols the [Bridge](#bridge) speaks.

## GPGNet

Forged Alliance does not speak JSON or HTTP. It connects to a local TCP port and exchanges length-prefixed binary frames with typed arguments.

**GPGNet** is Forged Alliance's binary TCP framing protocol. Each [`GpgMessage`](reference.md#gpgmessage) carries a command string and a vector of [`GpgArg`](reference.md#gpgarg) values (`std::int32_t` or `std::string`). [`EncodeGpgMessage`](reference.md#encodegpgmessage) serializes outgoing frames, and [`GpgDecoder`](reference.md#gpgdecoder) decodes incoming TCP chunks incrementally.

<details>
<summary>Example: encoding and decoding a GPGNet frame</summary>

```cpp
#include "bridge/GpgNet.h"

int main()
{
  native_ice::bridge::GpgMessage msg;
  msg.command = "GameState";
  msg.args = {std::string("Idle")};

  const auto wire = native_ice::bridge::EncodeGpgMessage(msg);

  native_ice::bridge::GpgDecoder decoder;
  decoder.Feed(wire.data(), wire.size());

  native_ice::bridge::GpgMessage decoded;
  bool invalid = false;
  if (!decoder.Pop(decoded, &invalid) || invalid) {
    return 1;
  }
  return decoded.command == "GameState" ? 0 : 1;
}
```

</details>

<details>
<summary>Aside: GPGNet wire layout and frame limits</summary>

Each frame encodes:
1. `uint32_le` command length followed by ASCII command bytes.
2. `uint32_le` argument count.
3. Each argument as tag `0` (`int32_le`) or tag `1` / `2` (`uint32_le` string length + bytes).

[`GpgDecoder`](reference.md#gpgdecoder) rejects frames whose command length exceeds 4096 bytes or string length exceeds 65536 bytes, sets `invalid = true`, and clears its buffer.

</details>

This unlocks [JSON-RPC](#json-rpc), which lets the FAF client control what the [Bridge](#bridge) sends over [GPGNet](#gpgnet).

## JSON-RPC

The FAF client needs to instruct the [Bridge](#bridge) when to host, join, connect to peers, or forward [GPGNet](#gpgnet) messages, and receive asynchronous state updates in return.

**JSON-RPC** ([`RpcProtocol`](reference.md#rpcprotocol)) is a newline-delimited JSON-RPC 2.0 TCP stream. Incoming lines invoke handlers registered in [`RpcCallbacks`](reference.md#rpccallbacks) (such as [`hostGame`](reference.md#hostgame), [`joinGame`](reference.md#joingame), [`connectToPeer`](reference.md#connecttopeer), [`sendToGpgNet`](reference.md#sendtogpgnet), and [`status`](reference.md#status)). Outgoing notifications (such as [`onConnectionStateChanged`](reference.md#onconnectionstatechanged) and [`onGpgNetMessageReceived`](reference.md#ongpgnetmessagereceived)) are queued until a client connects and drained in order.

<details>
<summary>Example: handling a JSON-RPC status request</summary>

```cpp
#include "bridge/RpcProtocol.h"

int main()
{
  native_ice::bridge::RpcProtocol rpc;
  rpc.OnClientConnected();

  native_ice::bridge::RpcCallbacks cb;
  cb.onStatus = []() {
    return nlohmann::json{{"id", 1001}};
  };

  rpc.HandleLine(R"({"jsonrpc":"2.0","id":1,"method":"status","params":[]})", cb);
  const auto out = rpc.DrainOutgoing();
  return out.size() == 1 ? 0 : 1;
}
```

</details>

This unlocks [Peer Sessions](#peer-session), which carry actual game UDP traffic when the client calls [`connectToPeer`](reference.md#connecttopeer).

## Peer Session

Forged Alliance only opens one UDP [Lobby Port](reference.md#--lobby-port) and addresses each remote peer by an IPv4 endpoint (`host:port`). It cannot speak ICE or STUN/TURN directly.

A **Peer Session** ([`PeerSession`](reference.md#peersession)) pairs one local UDP loopback socket (`127.0.0.1:<local_port>`) with one **ICE Agent** ([`IceAgent`](reference.md#iceagent)). When the [Bridge](#bridge) tells Forged Alliance to connect to a peer via [GPGNet](#gpgnet), it passes the Peer Session's local loopback port. Every datagram Forged Alliance sends to that loopback port is forwarded over [`IceAgent`](reference.md#iceagent), and every datagram arriving from the remote peer is sent to Forged Alliance's [Lobby Port](reference.md#--lobby-port).

[`PeerSession`](reference.md#peersession) reports lifecycle events through [`PeerSessionCallbacks`](reference.md#peersessioncallbacks) and exposes ICE state transitions as [`IceState`](reference.md#icestate) values formatted by [`IceStateName`](reference.md#icestatename).

<details>
<summary>Aside: Echo Packets and connectivity probing</summary>

Before forwarding game traffic, [`PeerSession`](reference.md#peersession) periodically sends an **Echo Packet** built with [`EncodeEchoPacket`](reference.md#encodeechopacket) over the ICE link. Incoming datagrams matching [`IsEchoPacket`](reference.md#isechopacket) are echoed or measured for RTT and dropped before reaching Forged Alliance's [Lobby Port](reference.md#--lobby-port). Any incoming game datagram also refreshes the peer keepalive timer so loss of echo packets alone does not trigger a spurious ICE restart, and [`--duplicate-ms`](reference.md#--duplicate-ms) (disabled by default; when enabled with `0`–`500` ms on direct ICE links and automatically disabled on TURN `relay` candidates) resends each outgoing game datagram after a short delay to reduce lockstep stalls on lossy networks.

</details>

This unlocks [Signalling](#signalling), which gives two Peer Sessions the ICE credentials and addresses they need to connect.

## Signalling

Two [`IceAgent`](reference.md#iceagent) instances cannot reach each other until they exchange ICE `ufrag`, `password`, and **Candidates**, and know which STUN/TURN servers to query.

**Signalling** converts local ICE descriptions into JSON payloads and remote JSON payloads back into SDP for `libjuice`:

- [`ParseIceServersJson`](reference.md#parseiceserversjson) parses [`setIceServers`](reference.md#seticeservers) arrays into [`IceServerConfig`](reference.md#iceserverconfig) entries.
- [`ParseLocalSdp`](reference.md#parselocalsdp) extracts [`CandidatesMessage`](reference.md#candidatesmessage) and [`Candidate`](reference.md#candidate) records from `libjuice`'s local SDP.
- [`SerializeCandidatesJson`](reference.md#serializecandidatesjson) formats [`CandidatesMessage`](reference.md#candidatesmessage) for [`onIceMsg`](reference.md#onicemsg).
- [`ParseCandidatesJson`](reference.md#parsecandidatesjson) and [`BuildRemoteSdp`](reference.md#buildremotesdp) turn incoming [`iceMsg`](reference.md#icemsg) payloads back into remote SDP.

<details>
<summary>Example: round-tripping CandidatesMessage JSON</summary>

```cpp
#include "netlink/Signal.h"

int main()
{
  native_ice::netlink::CandidatesMessage msg;
  msg.srcId = 1001;
  msg.destId = 1002;
  msg.ufrag = "ufrag123";
  msg.password = "pass1234567890";

  const auto json = native_ice::netlink::SerializeCandidatesJson(msg);
  const auto parsed = native_ice::netlink::ParseCandidatesJson(json);
  return (parsed && parsed->srcId == 1001 && parsed->destId == 1002) ? 0 : 1;
}
```

</details>
