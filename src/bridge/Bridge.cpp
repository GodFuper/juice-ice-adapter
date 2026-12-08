#include "bridge/Bridge.h"

#include "netlink/Signal.h"

#include <chrono>
#include <cstdlib>
#include <cstring>
#include <thread>

#ifdef _WIN32
#include <timeapi.h>
#endif

namespace native_ice::bridge
{
  namespace
  {
    std::uint16_t ParsePortArg(const char* v)
    {
      if (v == nullptr || *v == '\0') {
        return 0;
      }
      char* end = nullptr;
      const long parsed = std::strtol(v, &end, 10);
      if (end == v || *end != '\0' || parsed <= 0 || parsed > 65535) {
        return 0;
      }
      return static_cast<std::uint16_t>(parsed);
    }

    std::uint16_t QueryBoundPort(SocketHandle s)
    {
      sockaddr_in addr{};
      socklen_t len = sizeof(addr);
      if (getsockname(s, reinterpret_cast<sockaddr*>(&addr), &len) == 0) {
        return ntohs(addr.sin_port);
      }
      return 0;
    }

    std::uint16_t PickFreeUdpPort(const std::string& ip)
    {
      for (std::uint16_t candidate = 20000; candidate < 21000; ++candidate) {
        std::uint16_t port = candidate;
        SocketHandle s = BindUdpLoopback(ip, port);
        if (s != kInvalidSocket) {
          CloseSocket(s);
          return port;
        }
      }
      std::uint16_t ephemeral = 0;
      SocketHandle s = BindUdpLoopback(ip, ephemeral);
      if (s != kInvalidSocket) {
        CloseSocket(s);
      }
      return ephemeral;
    }

    nlohmann::json GpgArgsToJson(const std::vector<GpgArg>& args)
    {
      nlohmann::json arr = nlohmann::json::array();
      for (const auto& a : args) {
        if (std::holds_alternative<std::int32_t>(a)) {
          arr.push_back(std::get<std::int32_t>(a));
        } else {
          arr.push_back(std::get<std::string>(a));
        }
      }
      return arr;
    }

    std::vector<GpgArg> JsonToGpgArgs(const nlohmann::json& arr)
    {
      std::vector<GpgArg> args;
      if (!arr.is_array()) {
        return args;
      }
      for (const auto& item : arr) {
        if (item.is_number_integer()) {
          args.emplace_back(item.get<std::int32_t>());
        } else if (item.is_boolean()) {
          args.emplace_back(static_cast<std::int32_t>(item.get<bool>() ? 1 : 0));
        } else if (item.is_string()) {
          args.emplace_back(item.get<std::string>());
        } else {
          args.emplace_back(item.dump());
        }
      }
      return args;
    }
  } // namespace

  BridgeOptions ParseBridgeArgs(int argc, char** argv)
  {
    BridgeOptions opt;
    auto nextVal = [&](int& i) -> const char* {
      if (i + 1 < argc) {
        return argv[++i];
      }
      return nullptr;
    };

    for (int i = 1; i < argc; ++i) {
      const std::string arg = argv[i];
      if (arg == "--id") {
        if (const char* v = nextVal(i)) opt.id = std::atoll(v);
      } else if (arg == "--game-id") {
        nextVal(i);
      } else if (arg == "--login") {
        if (const char* v = nextVal(i)) opt.login = v;
      } else if (arg == "--rpc-port") {
        if (const char* v = nextVal(i)) opt.rpcPort = ParsePortArg(v);
      } else if (arg == "--gpgnet-port") {
        if (const char* v = nextVal(i)) opt.gpgnetPort = ParsePortArg(v);
      } else if (arg == "--lobby-port") {
        if (const char* v = nextVal(i)) opt.lobbyPort = ParsePortArg(v);
      } else if (arg == "--force-relay") {
        opt.forceRelay = true;
      } else if (arg == "--duplicate-ms") {
        if (const char* v = nextVal(i)) {
          if (std::string(v) == "off") {
            opt.duplicateMs = -1;
          } else {
            char* end = nullptr;
            const long parsed = std::strtol(v, &end, 10);
            if (end != v && *end == '\0') {
              if (parsed < 0) {
                opt.duplicateMs = -1;
              } else {
                opt.duplicateMs = static_cast<int>(parsed > 500 ? 500 : parsed);
              }
            }
          }
        }
      } else if (arg == "--bind-address") {
        if (const char* v = nextVal(i)) opt.bindAddress = v;
      } else if (arg == "--game-address") {
        if (const char* v = nextVal(i)) opt.gameAddress = v;
      } else if (arg == "--log-file") {
        if (const char* v = nextVal(i)) opt.logPath = v;
      }
      // Unknown flags (e.g. JVM/telemetry flags from FAF clients) are ignored.
    }
    return opt;
  }

  Logger::Logger(const std::string& path)
  {
    if (!path.empty()) {
      mFile = std::fopen(path.c_str(), "a");
    }
  }

  Logger::~Logger()
  {
    if (mFile != nullptr) {
      std::fclose(mFile);
      mFile = nullptr;
    }
  }

  void Logger::Write(const std::string& line)
  {
    std::lock_guard lock(mMutex);
    std::fprintf(stderr, "[juice-ice] %s\n", line.c_str());
    if (mFile != nullptr) {
      std::fprintf(mFile, "[juice-ice] %s\n", line.c_str());
      std::fflush(mFile);
    }
  }

  Bridge::Bridge(BridgeOptions options, Logger& log)
    : mOptions(std::move(options))
    , mLog(log)
  {
    mRpcCallbacks = BuildRpcCallbacks();
  }

  Bridge::~Bridge()
  {
    for (auto& [id, peer] : mPeers) {
      if (peer) {
        peer->Close();
      }
    }
    mPeers.clear();
    CloseSocket(mRpcClient);
    CloseSocket(mRpcListen);
    CloseSocket(mGpgClient);
    CloseSocket(mGpgListen);
  }

  bool Bridge::Listen()
  {
    if (mRpcListen != kInvalidSocket && mGpgListen != kInvalidSocket) {
      return true;
    }

    mRpcListen = ListenTcpLoopback(mOptions.rpcPort);
    if (mRpcListen == kInvalidSocket) {
      mLog.Write("Failed to listen on RPC port");
      return false;
    }
    mActualRpcPort = QueryBoundPort(mRpcListen);

    mGpgListen = ListenTcpLoopback(mOptions.gpgnetPort);
    if (mGpgListen == kInvalidSocket) {
      CloseSocket(mRpcListen);
      mActualRpcPort = 0;
      mLog.Write("Failed to listen on GPGNet port");
      return false;
    }
    mActualGpgnetPort = QueryBoundPort(mGpgListen);

    mLobbyPort = mOptions.lobbyPort != 0
      ? mOptions.lobbyPort
      : PickFreeUdpPort(mOptions.gameAddress);

    mLog.Write(
      "Listening RPC=" + std::to_string(mActualRpcPort) +
      " GPGNet=" + std::to_string(mActualGpgnetPort) +
      " LobbyUDP=" + std::to_string(mLobbyPort)
    );
    return true;
  }

  void Bridge::RequestStop()
  {
    mQuit = true;
  }

  int Bridge::Run()
  {
    if (!Listen()) {
      return 1;
    }

#ifdef _WIN32
    struct HighResTimerGuard
    {
      bool active = false;
      HighResTimerGuard() : active(timeBeginPeriod(1) == TIMERR_NOERROR) {}
      ~HighResTimerGuard()
      {
        if (active) {
          timeEndPeriod(1);
        }
      }
    } timerGuard;
#endif

    while (!mQuit) {
      std::vector<pollfd> fds;
      fds.reserve(4 + mPeers.size());

      auto addFd = [&](SocketHandle s, short events) {
        if (s != kInvalidSocket) {
          pollfd p{};
          p.fd = s;
          p.events = events;
          fds.push_back(p);
        }
      };

      addFd(mRpcListen, POLLIN);
      addFd(mRpcClient, static_cast<short>(POLLIN | (mRpcOut.empty() ? 0 : POLLOUT)));
      addFd(mGpgListen, POLLIN);
      addFd(mGpgClient, static_cast<short>(POLLIN | (mGpgOut.empty() ? 0 : POLLOUT)));
      for (const auto& [id, peer] : mPeers) {
        if (peer) {
          addFd(peer->UdpSocket(), POLLIN);
        }
      }

      if (!fds.empty()) {
#ifdef _WIN32
        WSAPoll(fds.data(), static_cast<ULONG>(fds.size()), 2);
#else
        poll(fds.data(), static_cast<nfds_t>(fds.size()), 2);
#endif
      }

      PollOnce();
    }
    return 0;
  }

  void Bridge::PollOnce()
  {
    AcceptRpc();
    AcceptGpg();
    ReadRpc();
    ReadGpg();

    auto queueRpcOutgoing = [&]() {
      const auto lines = mRpc.DrainOutgoing();
      for (const auto& line : lines) {
        const auto* ptr = reinterpret_cast<const std::uint8_t*>(line.data());
        mRpcOut.insert(mRpcOut.end(), ptr, ptr + line.size());
      }
    };

    queueRpcOutgoing();
    FlushTcp(mRpcClient, mRpcOut);
    FlushTcp(mGpgClient, mGpgOut);

    const auto now = std::chrono::steady_clock::now();
    for (auto& [id, peer] : mPeers) {
      if (peer) {
        peer->PollUdpToIce();
        peer->Tick(now);
      }
    }

    queueRpcOutgoing();
    FlushTcp(mRpcClient, mRpcOut);
    FlushTcp(mGpgClient, mGpgOut);
  }

  void Bridge::AcceptRpc()
  {
    if (mRpcListen == kInvalidSocket) {
      return;
    }
    SocketHandle client = accept(mRpcListen, nullptr, nullptr);
    if (client == kInvalidSocket) {
      return;
    }
    SetNonBlocking(client);
    if (mRpcClient != kInvalidSocket) {
      CloseSocket(mRpcClient);
      mRpc.OnClientDisconnected();
    }
    mRpcIn.clear();
    mRpcOut.clear();
    mRpcClient = client;
    mRpc.OnClientConnected();
    mLog.Write("RPC client connected");
  }

  void Bridge::ReadRpc()
  {
    if (mRpcClient == kInvalidSocket) {
      return;
    }
    char buf[4096];
    bool closed = false;
    while (true) {
      const int n = recv(mRpcClient, buf, sizeof(buf), 0);
      if (n > 0) {
        mRpcIn.append(buf, static_cast<std::size_t>(n));
        continue;
      }
      if (n == 0) {
        closed = true;
        break;
      }
      if (WouldBlock()) {
        break;
      }
      CloseSocket(mRpcClient);
      mRpc.OnClientDisconnected();
      mRpcIn.clear();
      mRpcOut.clear();
      return;
    }

    std::size_t pos = 0;
    while ((pos = mRpcIn.find('\n')) != std::string::npos) {
      std::string line = mRpcIn.substr(0, pos);
      mRpcIn.erase(0, pos + 1);
      if (!line.empty() && line.back() == '\r') {
        line.pop_back();
      }
      if (!line.empty()) {
        mRpc.HandleLine(line, mRpcCallbacks);
      }
    }

    if (closed) {
      CloseSocket(mRpcClient);
      mRpc.OnClientDisconnected();
      mRpcIn.clear();
      mRpcOut.clear();
      mLog.Write("RPC client disconnected");
    }
  }

  void Bridge::AcceptGpg()
  {
    if (mGpgListen == kInvalidSocket) {
      return;
    }
    SocketHandle client = accept(mGpgListen, nullptr, nullptr);
    if (client == kInvalidSocket) {
      return;
    }
    SetNonBlocking(client);
    CloseSocket(mGpgClient);
    mGpgIn = GpgDecoder{};
    mGpgOut.clear();
    mGpgClient = client;
    mRpc.NotifyConnectionStateChanged("Connected");
    mLog.Write("GPGNet game client connected");
  }

  void Bridge::ReadGpg()
  {
    if (mGpgClient == kInvalidSocket) {
      return;
    }
    std::uint8_t buf[4096];
    bool closed = false;
    while (true) {
      const int n = recv(mGpgClient, reinterpret_cast<char*>(buf), sizeof(buf), 0);
      if (n > 0) {
        mGpgIn.Feed(buf, static_cast<std::size_t>(n));
        continue;
      }
      if (n == 0) {
        closed = true;
        break;
      }
      if (WouldBlock()) {
        break;
      }
      CloseSocket(mGpgClient);
      mGpgIn = GpgDecoder{};
      mGpgOut.clear();
      mGameInLobby = false;
      mGameState = "None";
      mPendingLobbyMessages.clear();
      mRpc.NotifyConnectionStateChanged("Disconnected");
      return;
    }

    GpgMessage msg;
    bool invalid = false;
    while (mGpgIn.Pop(msg, &invalid)) {
      HandleGpgMessage(msg);
    }

    if (invalid || closed) {
      CloseSocket(mGpgClient);
      mGpgIn = GpgDecoder{};
      mGpgOut.clear();
      mGameInLobby = false;
      mGameState = "None";
      mPendingLobbyMessages.clear();
      mRpc.NotifyConnectionStateChanged("Disconnected");
      mLog.Write(invalid ? "GPGNet game client sent invalid frame, disconnected" : "GPGNet game client disconnected");
    }
  }

  void Bridge::HandleGpgMessage(const GpgMessage& msg)
  {
    if (msg.command == "GameState" && !msg.args.empty() &&
        std::holds_alternative<std::string>(msg.args[0]))
    {
      mGameState = std::get<std::string>(msg.args[0]);
      mLog.Write("GameState -> " + mGameState);
      if (mGameState == "Idle") {
        mGameInLobby = false;
        GpgMessage createLobby;
        createLobby.command = "CreateLobby";
        createLobby.args = {
          mInitMode,
          static_cast<std::int32_t>(mLobbyPort),
          mOptions.login,
          static_cast<std::int32_t>(mOptions.id),
          std::int32_t{1}
        };
        SendGpgMessage(createLobby);
      } else if (mGameState == "Lobby") {
        mGameInLobby = true;
        for (const auto& queued : mPendingLobbyMessages) {
          SendGpgMessage(queued);
        }
        mPendingLobbyMessages.clear();
      }
    }

    mRpc.NotifyGpgNetMessageReceived(msg.command, GpgArgsToJson(msg.args));
  }

  void Bridge::SendGpgMessage(const GpgMessage& msg)
  {
    if (mGpgClient == kInvalidSocket) {
      return;
    }
    const auto bytes = EncodeGpgMessage(msg);
    mGpgOut.insert(mGpgOut.end(), bytes.begin(), bytes.end());
    FlushTcp(mGpgClient, mGpgOut);
  }

  void Bridge::QueueOrSendLobbyMessage(const GpgMessage& msg)
  {
    if (mGameInLobby && mGpgClient != kInvalidSocket) {
      SendGpgMessage(msg);
    } else {
      mPendingLobbyMessages.push_back(msg);
    }
  }

  void Bridge::FlushTcp(SocketHandle& sock, std::vector<std::uint8_t>& outBuf)
  {
    while (!outBuf.empty() && sock != kInvalidSocket) {
      const int n = send(
        sock,
        reinterpret_cast<const char*>(outBuf.data()),
        static_cast<int>(outBuf.size()),
        0
      );
      if (n > 0) {
        outBuf.erase(outBuf.begin(), outBuf.begin() + n);
      } else if (WouldBlock()) {
        break;
      } else {
        outBuf.clear();
        if (sock == mRpcClient) {
          CloseSocket(mRpcClient);
          mRpc.OnClientDisconnected();
          mRpcIn.clear();
          mLog.Write("RPC client send failed, disconnected");
        } else if (sock == mGpgClient) {
          CloseSocket(mGpgClient);
          mGpgIn = GpgDecoder{};
          mGameInLobby = false;
          mGameState = "None";
          mPendingLobbyMessages.clear();
          mRpc.NotifyConnectionStateChanged("Disconnected");
          mLog.Write("GPGNet client send failed, disconnected");
        } else {
          CloseSocket(sock);
        }
        break;
      }
    }
  }

  PeerSession* Bridge::EnsurePeer(const std::string& login, std::int64_t remoteId, bool offerer)
  {
    auto it = mPeers.find(remoteId);
    if (it != mPeers.end() && it->second) {
      return it->second.get();
    }

    PeerSessionCallbacks cb;
    cb.onLocalCandidates = [this, remoteId](const netlink::CandidatesMessage& msg) {
      mRpc.NotifyIceMsg(mOptions.id, remoteId, netlink::SerializeCandidatesJson(msg));
    };
    cb.onIceStateChanged = [this, remoteId](netlink::IceState state) {
      mRpc.NotifyIceConnectionStateChanged(mOptions.id, remoteId, netlink::IceStateName(state));
    };
    cb.onConnectedChanged = [this, remoteId](bool connected) {
      mRpc.NotifyConnected(mOptions.id, remoteId, connected);
    };

    auto peer = std::make_unique<PeerSession>(
      mOptions.id,
      remoteId,
      login,
      offerer,
      mOptions.forceRelay,
      mOptions.bindAddress,
      mOptions.gameAddress,
      mLobbyPort,
      std::move(cb),
      mOptions.duplicateMs
    );
    if (!peer->Start(mIceServers)) {
      mLog.Write("Failed to start ICE agent for peer " + std::to_string(remoteId));
      peer->Close();
      return nullptr;
    }
    PeerSession* raw = peer.get();
    mPeers[remoteId] = std::move(peer);
    return raw;
  }

  RpcCallbacks Bridge::BuildRpcCallbacks()
  {
    RpcCallbacks cb;
    cb.onQuit = [this]() {
      RequestStop();
    };
    cb.onHostGame = [this](const std::string& map) {
      GpgMessage msg;
      msg.command = "HostGame";
      msg.args = {map};
      QueueOrSendLobbyMessage(msg);
    };
    cb.onJoinGame = [this](const std::string& login, std::int64_t id) {
      PeerSession* peer = EnsurePeer(login, id, false);
      if (peer == nullptr) {
        return;
      }
      const std::string addr = mOptions.gameAddress + ":" + std::to_string(peer->LocalUdpPort());
      GpgMessage msg;
      msg.command = "JoinGame";
      msg.args = {addr, login, static_cast<std::int32_t>(id)};
      QueueOrSendLobbyMessage(msg);
    };
    cb.onConnectToPeer = [this](const std::string& login, std::int64_t id, bool offerer) {
      PeerSession* peer = EnsurePeer(login, id, offerer);
      if (peer == nullptr) {
        return;
      }
      const std::string addr = mOptions.gameAddress + ":" + std::to_string(peer->LocalUdpPort());
      GpgMessage msg;
      msg.command = "ConnectToPeer";
      msg.args = {addr, login, static_cast<std::int32_t>(id)};
      QueueOrSendLobbyMessage(msg);
    };
    cb.onDisconnectFromPeer = [this](std::int64_t id) {
      GpgMessage msg;
      msg.command = "DisconnectFromPeer";
      msg.args = {static_cast<std::int32_t>(id)};
      QueueOrSendLobbyMessage(msg);
      auto it = mPeers.find(id);
      if (it != mPeers.end()) {
        if (it->second) {
          it->second->Close();
        }
        mPeers.erase(it);
      }
    };
    cb.onSetLobbyInitMode = [this](const std::string& mode) {
      if (mode == "auto" || mode == "1") {
        mInitMode = 1;
      } else {
        mInitMode = 0;
      }
    };
    cb.onSetIceServers = [this](const nlohmann::json& servers) {
      mIceServers = netlink::ParseIceServersJson(servers);
    };
    cb.onIceMsg = [this](std::int64_t remoteId, const nlohmann::json& payload) {
      const auto parsed = netlink::ParseCandidatesJson(payload);
      if (!parsed.has_value()) {
        return;
      }
      auto it = mPeers.find(remoteId);
      if (it != mPeers.end() && it->second) {
        it->second->OnRemoteIceMsg(*parsed);
      } else {
        mLog.Write("Ignoring early iceMsg for unknown peer " + std::to_string(remoteId));
      }
    };
    cb.onSendToGpgNet = [this](const std::string& header, const nlohmann::json& args) {
      GpgMessage msg;
      msg.command = header;
      msg.args = JsonToGpgArgs(args);
      SendGpgMessage(msg);
    };
    cb.onStatus = [this]() {
      nlohmann::json relays = nlohmann::json::array();
      for (const auto& [id, peer] : mPeers) {
        if (!peer) continue;
        relays.push_back({
          {"remote_player_id", peer->RemoteId()},
          {"remote_player_login", peer->RemoteLogin()},
          {"local_game_udp_port", peer->LocalUdpPort()},
          {"ice", {
            {"state", netlink::IceStateName(peer->State())},
            {"connected", peer->IsConnected()},
            {"offerer", peer->IsOfferer()}
          }}
        });
      }
      return nlohmann::json{
        {"version", "juice-ice-adapter"},
        {"ice_servers_size", mIceServers.size()},
        {"lobby_port", mLobbyPort},
        {"init_mode", mInitMode == 1 ? "auto" : "normal"},
        {"options", {
          {"player_id", mOptions.id},
          {"player_login", mOptions.login},
          {"rpc_port", mActualRpcPort},
          {"gpgnet_port", mActualGpgnetPort},
          {"force_relay", mOptions.forceRelay}
        }},
        {"gpgnet", {
          {"connected", mGpgClient != kInvalidSocket},
          {"game_state", mGameState}
        }},
        {"relays", std::move(relays)}
      };
    };
    return cb;
  }
} // namespace native_ice::bridge
