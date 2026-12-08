#include <gtest/gtest.h>
#include "bridge/Bridge.h"
#include "bridge/GpgNet.h"
#include "bridge/Socket.h"

#include <nlohmann/json.hpp>

#include <algorithm>
#include <chrono>
#include <string>
#include <thread>
#include <vector>

using namespace native_ice::bridge;

namespace
{
  SocketHandle ConnectTcpLoopback(std::uint16_t port)
  {
    SocketHandle s = socket(AF_INET, SOCK_STREAM, IPPROTO_TCP);
    if (s == kInvalidSocket) {
      return kInvalidSocket;
    }
    sockaddr_in addr{};
    addr.sin_family = AF_INET;
    addr.sin_addr.s_addr = htonl(INADDR_LOOPBACK);
    addr.sin_port = htons(port);
    if (connect(s, reinterpret_cast<const sockaddr*>(&addr), sizeof(addr)) != 0) {
      CloseSocket(s);
      return kInvalidSocket;
    }
    SetNonBlocking(s);
    return s;
  }

  void SendAllTcp(SocketHandle s, const std::uint8_t* data, std::size_t size)
  {
    std::size_t sent = 0;
    while (sent < size) {
      const int n = send(s, reinterpret_cast<const char*>(data + sent), static_cast<int>(size - sent), 0);
      if (n > 0) {
        sent += static_cast<std::size_t>(n);
      } else if (WouldBlock()) {
        std::this_thread::sleep_for(std::chrono::milliseconds(1));
      } else {
        break;
      }
    }
  }

  void SendRpcLine(SocketHandle s, const nlohmann::json& j)
  {
    const std::string line = j.dump() + "\n";
    SendAllTcp(s, reinterpret_cast<const std::uint8_t*>(line.data()), line.size());
  }

  void SendGpg(SocketHandle s, const GpgMessage& msg)
  {
    const auto bytes = EncodeGpgMessage(msg);
    SendAllTcp(s, bytes.data(), bytes.size());
  }

  void DrainRpcLines(SocketHandle s, std::string& buf, std::vector<nlohmann::json>& out)
  {
    char tmp[4096];
    while (true) {
      const int n = recv(s, tmp, sizeof(tmp), 0);
      if (n > 0) {
        buf.append(tmp, static_cast<std::size_t>(n));
      } else {
        break;
      }
    }
    std::size_t pos = 0;
    while ((pos = buf.find('\n')) != std::string::npos) {
      std::string line = buf.substr(0, pos);
      buf.erase(0, pos + 1);
      if (!line.empty() && line.back() == '\r') {
        line.pop_back();
      }
      if (!line.empty()) {
        out.push_back(nlohmann::json::parse(line));
      }
    }
  }

  void DrainGpgMessages(SocketHandle s, GpgDecoder& dec, std::vector<GpgMessage>& out)
  {
    std::uint8_t tmp[4096];
    while (true) {
      const int n = recv(s, reinterpret_cast<char*>(tmp), sizeof(tmp), 0);
      if (n > 0) {
        dec.Feed(tmp, static_cast<std::size_t>(n));
      } else {
        break;
      }
    }
    GpgMessage msg;
    while (dec.Pop(msg)) {
      out.push_back(std::move(msg));
    }
  }

  std::uint16_t ExtractPortFromAddr(const std::string& addr)
  {
    const auto colon = addr.rfind(':');
    if (colon == std::string::npos) {
      return 0;
    }
    return static_cast<std::uint16_t>(std::stoi(addr.substr(colon + 1)));
  }
} // namespace

TEST(BridgeIntegrationTests, FullEndToEndLobbyConnectAndUdpDelivery)
{
  ASSERT_TRUE(SocketsInit());

  std::uint16_t gamePortA = 0;
  std::uint16_t gamePortB = 0;
  SocketHandle gameSockA = BindUdpLoopback("127.0.0.1", gamePortA);
  SocketHandle gameSockB = BindUdpLoopback("127.0.0.1", gamePortB);
  ASSERT_NE(gameSockA, kInvalidSocket);
  ASSERT_NE(gameSockB, kInvalidSocket);

  Logger log("");

  BridgeOptions optA;
  optA.id = 1;
  optA.login = "PlayerA";
  optA.rpcPort = 0;
  optA.gpgnetPort = 0;
  optA.lobbyPort = gamePortA;

  BridgeOptions optB;
  optB.id = 2;
  optB.login = "PlayerB";
  optB.rpcPort = 0;
  optB.gpgnetPort = 0;
  optB.lobbyPort = gamePortB;

  Bridge bridgeA(optA, log);
  Bridge bridgeB(optB, log);
  ASSERT_TRUE(bridgeA.Listen());
  ASSERT_TRUE(bridgeB.Listen());
  ASSERT_NE(bridgeA.RpcPort(), 0);
  ASSERT_NE(bridgeA.GpgnetPort(), 0);
  ASSERT_NE(bridgeB.RpcPort(), 0);
  ASSERT_NE(bridgeB.GpgnetPort(), 0);

  SocketHandle rpcA = ConnectTcpLoopback(bridgeA.RpcPort());
  SocketHandle gpgA = ConnectTcpLoopback(bridgeA.GpgnetPort());
  SocketHandle rpcB = ConnectTcpLoopback(bridgeB.RpcPort());
  SocketHandle gpgB = ConnectTcpLoopback(bridgeB.GpgnetPort());
  ASSERT_NE(rpcA, kInvalidSocket);
  ASSERT_NE(gpgA, kInvalidSocket);
  ASSERT_NE(rpcB, kInvalidSocket);
  ASSERT_NE(gpgB, kInvalidSocket);

  auto pump = [&](int iters = 1) {
    for (int i = 0; i < iters; ++i) {
      bridgeA.PollOnce();
      bridgeB.PollOnce();
    }
  };
  pump(5);

  SendRpcLine(rpcA, {{"jsonrpc", "2.0"}, {"id", 1}, {"method", "setLobbyInitMode"}, {"params", {"auto"}}});
  SendRpcLine(rpcB, {{"jsonrpc", "2.0"}, {"id", 1}, {"method", "setLobbyInitMode"}, {"params", {"normal"}}});
  pump(5);

  SendGpg(gpgA, GpgMessage{"GameState", {std::string{"Idle"}}});
  SendGpg(gpgB, GpgMessage{"GameState", {std::string{"Idle"}}});

  GpgDecoder gpgDecA, gpgDecB;
  std::vector<GpgMessage> gpgMsgsA, gpgMsgsB;
  const auto idleDeadline = std::chrono::steady_clock::now() + std::chrono::seconds(2);
  while (std::chrono::steady_clock::now() < idleDeadline) {
    pump(2);
    DrainGpgMessages(gpgA, gpgDecA, gpgMsgsA);
    DrainGpgMessages(gpgB, gpgDecB, gpgMsgsB);
    if (!gpgMsgsA.empty() && !gpgMsgsB.empty()) {
      break;
    }
    std::this_thread::sleep_for(std::chrono::milliseconds(5));
  }

  ASSERT_FALSE(gpgMsgsA.empty());
  ASSERT_FALSE(gpgMsgsB.empty());
  EXPECT_EQ(gpgMsgsA[0].command, "CreateLobby");
  EXPECT_EQ(std::get<std::int32_t>(gpgMsgsA[0].args[0]), 1);
  EXPECT_EQ(gpgMsgsB[0].command, "CreateLobby");
  EXPECT_EQ(std::get<std::int32_t>(gpgMsgsB[0].args[0]), 0);

  SendGpg(gpgA, GpgMessage{"GameState", {std::string{"Lobby"}}});
  SendGpg(gpgB, GpgMessage{"GameState", {std::string{"Lobby"}}});
  pump(5);

  SendRpcLine(rpcA, {{"jsonrpc", "2.0"}, {"id", 2}, {"method", "connectToPeer"}, {"params", {"PlayerB", 2, true}}});
  SendRpcLine(rpcB, {{"jsonrpc", "2.0"}, {"id", 2}, {"method", "connectToPeer"}, {"params", {"PlayerA", 1, false}}});

  std::string rpcBufA, rpcBufB;
  std::vector<nlohmann::json> rpcMsgsA, rpcMsgsB;
  bool connectedA = false;
  bool connectedB = false;
  bool sawIceStateA = false;
  bool sawIceStateB = false;
  std::uint16_t peerUdpPortA = 0;

  const auto connDeadline = std::chrono::steady_clock::now() + std::chrono::seconds(6);
  while (std::chrono::steady_clock::now() < connDeadline) {
    pump(2);
    DrainRpcLines(rpcA, rpcBufA, rpcMsgsA);
    DrainRpcLines(rpcB, rpcBufB, rpcMsgsB);
    DrainGpgMessages(gpgA, gpgDecA, gpgMsgsA);
    DrainGpgMessages(gpgB, gpgDecB, gpgMsgsB);

    for (const auto& m : rpcMsgsA) {
      if (m.contains("method")) {
        const std::string method = m["method"].get<std::string>();
        if (method == "onIceMsg") {
          SendRpcLine(rpcB, {{"jsonrpc", "2.0"}, {"id", 10}, {"method", "iceMsg"}, {"params", {1, m["params"][2]}}});
        } else if (method == "onIceConnectionStateChanged") {
          sawIceStateA = true;
        } else if (method == "onConnected" && m["params"][2].get<bool>()) {
          connectedA = true;
        }
      }
    }
    rpcMsgsA.clear();

    for (const auto& m : rpcMsgsB) {
      if (m.contains("method")) {
        const std::string method = m["method"].get<std::string>();
        if (method == "onIceMsg") {
          SendRpcLine(rpcA, {{"jsonrpc", "2.0"}, {"id", 10}, {"method", "iceMsg"}, {"params", {2, m["params"][2]}}});
        } else if (method == "onIceConnectionStateChanged") {
          sawIceStateB = true;
        } else if (method == "onConnected" && m["params"][2].get<bool>()) {
          connectedB = true;
        }
      }
    }
    rpcMsgsB.clear();

    for (const auto& gm : gpgMsgsA) {
      if (gm.command == "ConnectToPeer" && !gm.args.empty()) {
        peerUdpPortA = ExtractPortFromAddr(std::get<std::string>(gm.args[0]));
      }
    }

    if (connectedA && connectedB && peerUdpPortA != 0) {
      break;
    }
    std::this_thread::sleep_for(std::chrono::milliseconds(10));
  }

  ASSERT_TRUE(sawIceStateA);
  ASSERT_TRUE(sawIceStateB);
  ASSERT_TRUE(connectedA);
  ASSERT_TRUE(connectedB);
  ASSERT_NE(peerUdpPortA, 0);

  sockaddr_in dst{};
  dst.sin_family = AF_INET;
  inet_pton(AF_INET, "127.0.0.1", &dst.sin_addr);
  dst.sin_port = htons(peerUdpPortA);
  const std::string payload = "e2e-supcom-packet";
  const int sent = sendto(
    gameSockA,
    payload.data(),
    static_cast<int>(payload.size()),
    0,
    reinterpret_cast<const sockaddr*>(&dst),
    sizeof(dst)
  );
  ASSERT_EQ(sent, static_cast<int>(payload.size()));

  std::string received;
  const auto udpDeadline = std::chrono::steady_clock::now() + std::chrono::seconds(3);
  while (std::chrono::steady_clock::now() < udpDeadline) {
    pump(2);
    char buf[2048]{};
    sockaddr_in from{};
    socklen_t fromLen = sizeof(from);
    const int n = recvfrom(gameSockB, buf, sizeof(buf), 0, reinterpret_cast<sockaddr*>(&from), &fromLen);
    if (n > 0) {
      received.assign(buf, static_cast<std::size_t>(n));
      break;
    }
    std::this_thread::sleep_for(std::chrono::milliseconds(5));
  }

  EXPECT_EQ(received, payload);

  CloseSocket(rpcA);
  CloseSocket(gpgA);
  CloseSocket(rpcB);
  CloseSocket(gpgB);
  CloseSocket(gameSockA);
  CloseSocket(gameSockB);
}

TEST(BridgeIntegrationTests, HandlesFragmentedTcpStatusAndQuit)
{
  ASSERT_TRUE(SocketsInit());

  Logger log("");
  BridgeOptions opt;
  opt.id = 77;
  opt.login = "FragPlayer";
  opt.rpcPort = 0;
  opt.gpgnetPort = 0;

  Bridge bridge(opt, log);
  ASSERT_TRUE(bridge.Listen());

  SocketHandle rpc = ConnectTcpLoopback(bridge.RpcPort());
  ASSERT_NE(rpc, kInvalidSocket);
  bridge.PollOnce();

  // Send status request in fragmented 3-byte chunks.
  const std::string statusReq = R"({"jsonrpc":"2.0","id":42,"method":"status","params":[]})" "\n";
  for (std::size_t i = 0; i < statusReq.size(); i += 3) {
    const std::size_t len = (std::min)(std::size_t{3}, statusReq.size() - i);
    SendAllTcp(rpc, reinterpret_cast<const std::uint8_t*>(statusReq.data() + i), len);
    bridge.PollOnce();
  }

  std::string rpcBuf;
  std::vector<nlohmann::json> responses;
  const auto deadline = std::chrono::steady_clock::now() + std::chrono::seconds(2);
  while (std::chrono::steady_clock::now() < deadline && responses.empty()) {
    bridge.PollOnce();
    DrainRpcLines(rpc, rpcBuf, responses);
    std::this_thread::sleep_for(std::chrono::milliseconds(5));
  }

  ASSERT_FALSE(responses.empty());
  EXPECT_EQ(responses[0]["id"], 42);
  EXPECT_EQ(responses[0]["result"]["version"], "juice-ice-adapter");
  EXPECT_TRUE(responses[0]["result"].contains("gpgnet"));

  SendRpcLine(rpc, {{"jsonrpc", "2.0"}, {"id", 43}, {"method", "quit"}, {"params", nlohmann::json::array()}});
  bridge.PollOnce();

  CloseSocket(rpc);
}

TEST(BridgeIntegrationTests, ParseBridgeArgsValidatesPortRange)
{
  const char* argv[] = {
    "juice-ice-adapter",
    "--rpc-port", "99999",
    "--gpgnet-port", "abc",
    "--lobby-port", "20000"
  };
  const BridgeOptions opt = ParseBridgeArgs(7, const_cast<char**>(argv));
  EXPECT_EQ(opt.rpcPort, 0);
  EXPECT_EQ(opt.gpgnetPort, 0);
  EXPECT_EQ(opt.lobbyPort, 20000);
}

TEST(BridgeIntegrationTests, ProcessesFinalQuitBeforeClientClose)
{
  ASSERT_TRUE(SocketsInit());

  Logger log("");
  BridgeOptions opt;
  opt.id = 88;
  opt.login = "QuitPlayer";
  Bridge bridge(opt, log);
  ASSERT_TRUE(bridge.Listen());

  SocketHandle rpc = ConnectTcpLoopback(bridge.RpcPort());
  ASSERT_NE(rpc, kInvalidSocket);
  bridge.PollOnce();

  SendRpcLine(rpc, {{"jsonrpc", "2.0"}, {"id", 1}, {"method", "quit"}, {"params", nlohmann::json::array()}});
  CloseSocket(rpc);

  const auto deadline = std::chrono::steady_clock::now() + std::chrono::seconds(2);
  while (std::chrono::steady_clock::now() < deadline && !bridge.IsStopped()) {
    bridge.PollOnce();
    std::this_thread::sleep_for(std::chrono::milliseconds(5));
  }
  EXPECT_TRUE(bridge.IsStopped());
}
