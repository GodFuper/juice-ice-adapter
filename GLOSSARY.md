# Glossary

Canonical terms for `juice-ice-adapter`. Every page in `docs/` uses these terms in this exact spelling and sense.

- **Bridge**: The central event-loop component (`Bridge`) that accepts one JSON-RPC client, one GPGNet client, and manages all Peer Sessions.
- **Candidate**: A single ICE transport address (host, srflx, or relay) exchanged during Signalling.
- **Echo Packet**: A small internal UDP packet sent over an ICE link to measure round-trip time and confirm connectivity before forwarding game traffic.
- **Force Relay**: A mode (`--force-relay` / `forceRelay`) that strips non-relay candidates so traffic travels only through TURN servers.
- **GPGNet**: Forged Alliance's binary TCP framing protocol (`uint32_le` command length, command bytes, `uint32_le` argument count, typed arguments).
- **ICE Agent**: The `libjuice` wrapper (`IceAgent`) that gathers local candidates, performs connectivity checks, and sends/receives encrypted datagrams for one peer.
- **JSON-RPC**: The newline-delimited JSON-RPC 2.0 TCP protocol (`RpcProtocol`) used by a FAF client to control the Bridge and receive state notifications.
- **Lobby Port**: The local UDP port on the Game Address where Forged Alliance listens for game packets.
- **Peer Session**: A per-peer pairing (`PeerSession`) of one `IceAgent` and one local UDP loopback socket that relays datagrams between Forged Alliance and the remote peer.
- **Signalling**: The exchange of `CandidatesMessage` payloads and `IceServerConfig` lists over JSON-RPC to establish peer-to-peer ICE links.
