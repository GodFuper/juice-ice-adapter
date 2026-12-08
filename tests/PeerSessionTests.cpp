#include <gtest/gtest.h>
#include "bridge/PeerSession.h"
#include "bridge/Socket.h"

#include <chrono>
#include <cstring>
#include <optional>
#include <string>
#include <thread>
#include <vector>

using namespace native_ice::bridge;
using namespace native_ice::netlink;

namespace
{
  struct UdpRecvResult
  {
    bool ok = false;
    std::string data;
  };

  UdpRecvResult TryRecvUdp(SocketHandle sock)
  {
    char buf[2048]{};
    sockaddr_in from{};
    socklen_t fromLen = sizeof(from);
    const int n = recvfrom(sock, buf, sizeof(buf), 0, reinterpret_cast<sockaddr*>(&from), &fromLen);
    if (n > 0) {
      return {true, std::string(buf, static_cast<std::size_t>(n))};
    }
    return {false, {}};
  }
} // namespace

TEST(PeerSessionTests, EchoPacketEncodingAndDetection)
{
  const auto pkt = EncodeEchoPacket(123456789ULL);
  ASSERT_EQ(pkt.size(), 9u);
  EXPECT_EQ(pkt[0], static_cast<std::uint8_t>('e'));
  EXPECT_TRUE(IsEchoPacket(pkt.data(), pkt.size()));

  const std::uint8_t gamePkt[] = {'d', 1, 2, 3};
  EXPECT_FALSE(IsEchoPacket(gamePkt, sizeof(gamePkt)));
  EXPECT_FALSE(IsEchoPacket(pkt.data(), 8));
}

TEST(PeerSessionTests, TwoLocalPeerSessionsExchangeDataOverUdp)
{
  ASSERT_TRUE(SocketsInit());

  std::uint16_t portA = 0;
  std::uint16_t portB = 0;
  SocketHandle gameSockA = BindUdpLoopback("127.0.0.1", portA);
  SocketHandle gameSockB = BindUdpLoopback("127.0.0.1", portB);
  ASSERT_NE(gameSockA, kInvalidSocket);
  ASSERT_NE(gameSockB, kInvalidSocket);

  std::optional<CandidatesMessage> msgFromA;
  std::optional<CandidatesMessage> msgFromB;

  std::unique_ptr<PeerSession> sessionA;
  std::unique_ptr<PeerSession> sessionB;

  PeerSessionCallbacks cbA;
  cbA.onLocalCandidates = [&](const CandidatesMessage& msg) { msgFromA = msg; };

  PeerSessionCallbacks cbB;
  cbB.onLocalCandidates = [&](const CandidatesMessage& msg) { msgFromB = msg; };

  sessionA = std::make_unique<PeerSession>(1, 2, "PlayerB", true, false, "127.0.0.1", "127.0.0.1", portA, cbA);
  sessionB = std::make_unique<PeerSession>(2, 1, "PlayerA", false, false, "127.0.0.1", "127.0.0.1", portB, cbB);

  ASSERT_TRUE(sessionA->Start({}));
  ASSERT_TRUE(sessionB->Start({}));

  bool forwardedAtoB = false;
  bool forwardedBtoA = false;

  const auto deadline = std::chrono::steady_clock::now() + std::chrono::seconds(5);
  while (std::chrono::steady_clock::now() < deadline) {
    const auto now = std::chrono::steady_clock::now();
    sessionA->Tick(now);
    sessionB->Tick(now);

    if (!forwardedAtoB && msgFromA.has_value()) {
      forwardedAtoB = true;
      sessionB->OnRemoteIceMsg(*msgFromA);
    }
    if (!forwardedBtoA && msgFromB.has_value()) {
      forwardedBtoA = true;
      sessionA->OnRemoteIceMsg(*msgFromB);
    }

    if (sessionA->IsConnected() && sessionB->IsConnected()) {
      break;
    }
    std::this_thread::sleep_for(std::chrono::milliseconds(10));
  }

  ASSERT_TRUE(sessionA->IsConnected());
  ASSERT_TRUE(sessionB->IsConnected());

  sockaddr_in dst{};
  dst.sin_family = AF_INET;
  inet_pton(AF_INET, "127.0.0.1", &dst.sin_addr);
  dst.sin_port = htons(sessionA->LocalUdpPort());
  const std::string payload = "hello-supcom";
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
  const auto recvDeadline = std::chrono::steady_clock::now() + std::chrono::seconds(3);
  while (std::chrono::steady_clock::now() < recvDeadline) {
    sessionA->PollUdpToIce();
    sessionB->PollUdpToIce();
    const auto now = std::chrono::steady_clock::now();
    sessionA->Tick(now);
    sessionB->Tick(now);

    const auto res = TryRecvUdp(gameSockB);
    if (res.ok) {
      received = res.data;
      break;
    }
    std::this_thread::sleep_for(std::chrono::milliseconds(5));
  }

  EXPECT_EQ(received, payload);

  sessionA->Close();
  sessionB->Close();
  CloseSocket(gameSockA);
  CloseSocket(gameSockB);
}

TEST(PeerSessionTests, AnswererRestartsWhenOffererSendsNewUfrag)
{
  ASSERT_TRUE(SocketsInit());

  int answererEmissions = 0;
  std::string lastAnswererUfrag;

  PeerSessionCallbacks cbB;
  cbB.onLocalCandidates = [&](const CandidatesMessage& msg) {
    ++answererEmissions;
    lastAnswererUfrag = msg.ufrag;
  };

  PeerSession answerer(2, 1, "PlayerA", false, false, "127.0.0.1", "127.0.0.1", 15000, cbB);
  ASSERT_TRUE(answerer.Start({}));

  CandidatesMessage offer1;
  offer1.srcId = 1;
  offer1.destId = 2;
  offer1.ufrag = "ufrag_initial";
  offer1.password = "pass_initial_1234567890";
  Candidate c1;
  c1.foundation = "1";
  c1.protocol = "udp";
  c1.priority = 2130706431;
  c1.ip = "127.0.0.1";
  c1.port = 50001;
  c1.type = "HOST_CANDIDATE";
  offer1.candidates.push_back(c1);

  answerer.OnRemoteIceMsg(offer1);

  const auto deadline1 = std::chrono::steady_clock::now() + std::chrono::seconds(3);
  while (std::chrono::steady_clock::now() < deadline1 && answererEmissions < 1) {
    answerer.Tick(std::chrono::steady_clock::now());
    std::this_thread::sleep_for(std::chrono::milliseconds(10));
  }
  ASSERT_GE(answererEmissions, 1);
  const int countAfterFirst = answererEmissions;

  CandidatesMessage offer2 = offer1;
  offer2.ufrag = "ufrag_restarted";
  offer2.password = "pass_restarted_12345678";
  answerer.OnRemoteIceMsg(offer2);

  const auto deadline2 = std::chrono::steady_clock::now() + std::chrono::seconds(3);
  while (std::chrono::steady_clock::now() < deadline2 && answererEmissions <= countAfterFirst) {
    answerer.Tick(std::chrono::steady_clock::now());
    std::this_thread::sleep_for(std::chrono::milliseconds(10));
  }
  EXPECT_GT(answererEmissions, countAfterFirst);

  answerer.Close();
}

TEST(PeerSessionTests, OffererRestartsOnEchoTimeout)
{
  ASSERT_TRUE(SocketsInit());

  int offererEmissions = 0;
  int disconnectCount = 0;
  std::optional<CandidatesMessage> msgFromA;
  std::optional<CandidatesMessage> msgFromB;

  PeerSessionCallbacks cbA;
  cbA.onLocalCandidates = [&](const CandidatesMessage& msg) {
    ++offererEmissions;
    msgFromA = msg;
  };
  cbA.onConnectedChanged = [&](bool connected) {
    if (!connected) {
      ++disconnectCount;
    }
  };

  PeerSessionCallbacks cbB;
  cbB.onLocalCandidates = [&](const CandidatesMessage& msg) {
    msgFromB = msg;
  };

  PeerSession offerer(1, 2, "PlayerB", true, false, "127.0.0.1", "127.0.0.1", 15001, cbA);
  PeerSession answerer(2, 1, "PlayerA", false, false, "127.0.0.1", "127.0.0.1", 15002, cbB);
  ASSERT_TRUE(offerer.Start({}));
  ASSERT_TRUE(answerer.Start({}));

  bool sentA = false;
  bool sentB = false;
  const auto deadline = std::chrono::steady_clock::now() + std::chrono::seconds(5);
  while (std::chrono::steady_clock::now() < deadline) {
    const auto now = std::chrono::steady_clock::now();
    offerer.Tick(now);
    answerer.Tick(now);
    if (!sentA && msgFromA.has_value()) {
      sentA = true;
      answerer.OnRemoteIceMsg(*msgFromA);
    }
    if (!sentB && msgFromB.has_value()) {
      sentB = true;
      offerer.OnRemoteIceMsg(*msgFromB);
    }
    if (offerer.IsConnected() && answerer.IsConnected()) {
      break;
    }
    std::this_thread::sleep_for(std::chrono::milliseconds(10));
  }
  ASSERT_TRUE(offerer.IsConnected());
  const int emissionsBeforeTimeout = offererEmissions;

  // Simulate 11 seconds without echo replies: offerer should restart IceAgent.
  offerer.Tick(std::chrono::steady_clock::now() + std::chrono::seconds(11));
  EXPECT_FALSE(offerer.IsConnected());
  EXPECT_GE(disconnectCount, 1);

  const auto restartDeadline = std::chrono::steady_clock::now() + std::chrono::seconds(3);
  while (std::chrono::steady_clock::now() < restartDeadline && offererEmissions <= emissionsBeforeTimeout) {
    offerer.Tick(std::chrono::steady_clock::now());
    std::this_thread::sleep_for(std::chrono::milliseconds(10));
  }
  EXPECT_GT(offererEmissions, emissionsBeforeTimeout);

  offerer.Close();
  answerer.Close();
}

TEST(PeerSessionTests, RestartUnderActiveUdpTrafficIsThreadSafe)
{
  ASSERT_TRUE(SocketsInit());

  std::uint16_t portA = 0;
  SocketHandle gameSockA = BindUdpLoopback("127.0.0.1", portA);
  ASSERT_NE(gameSockA, kInvalidSocket);

  std::optional<CandidatesMessage> msgFromA;
  std::optional<CandidatesMessage> msgFromB;

  PeerSessionCallbacks cbA;
  cbA.onLocalCandidates = [&](const CandidatesMessage& msg) { msgFromA = msg; };
  PeerSessionCallbacks cbB;
  cbB.onLocalCandidates = [&](const CandidatesMessage& msg) { msgFromB = msg; };

  PeerSession offerer(1, 2, "PlayerB", true, false, "127.0.0.1", "127.0.0.1", portA, cbA);
  PeerSession answerer(2, 1, "PlayerA", false, false, "127.0.0.1", "127.0.0.1", 15003, cbB);
  ASSERT_TRUE(offerer.Start({}));
  ASSERT_TRUE(answerer.Start({}));

  bool sentA = false;
  bool sentB = false;
  const auto deadline = std::chrono::steady_clock::now() + std::chrono::seconds(5);
  while (std::chrono::steady_clock::now() < deadline) {
    const auto now = std::chrono::steady_clock::now();
    offerer.Tick(now);
    answerer.Tick(now);
    if (!sentA && msgFromA.has_value()) {
      sentA = true;
      answerer.OnRemoteIceMsg(*msgFromA);
    }
    if (!sentB && msgFromB.has_value()) {
      sentB = true;
      offerer.OnRemoteIceMsg(*msgFromB);
    }
    if (offerer.IsConnected() && answerer.IsConnected()) {
      break;
    }
    std::this_thread::sleep_for(std::chrono::milliseconds(10));
  }
  ASSERT_TRUE(offerer.IsConnected());

  sockaddr_in dst{};
  dst.sin_family = AF_INET;
  inet_pton(AF_INET, "127.0.0.1", &dst.sin_addr);
  dst.sin_port = htons(offerer.LocalUdpPort());
  const std::string payload = "traffic-during-restart";

  for (int i = 0; i < 10; ++i) {
    sendto(gameSockA, payload.data(), static_cast<int>(payload.size()), 0,
           reinterpret_cast<const sockaddr*>(&dst), sizeof(dst));
    offerer.PollUdpToIce();
    answerer.PollUdpToIce();
    if (i == 5) {
      offerer.Tick(std::chrono::steady_clock::now() + std::chrono::seconds(11));
    } else {
      offerer.Tick(std::chrono::steady_clock::now());
    }
    answerer.Tick(std::chrono::steady_clock::now());
    std::this_thread::sleep_for(std::chrono::milliseconds(5));
  }

  offerer.Close();
  answerer.Close();
  CloseSocket(gameSockA);
}

TEST(PeerSessionTests, OffererDoesNotRestartWhileReceivingGameData)
{
  ASSERT_TRUE(SocketsInit());

  std::uint16_t portA = 0;
  std::uint16_t portB = 0;
  SocketHandle gameSockA = BindUdpLoopback("127.0.0.1", portA);
  SocketHandle gameSockB = BindUdpLoopback("127.0.0.1", portB);
  ASSERT_NE(gameSockA, kInvalidSocket);
  ASSERT_NE(gameSockB, kInvalidSocket);

  std::optional<CandidatesMessage> msgFromA;
  std::optional<CandidatesMessage> msgFromB;
  int offererEmissions = 0;

  PeerSessionCallbacks cbA;
  cbA.onLocalCandidates = [&](const CandidatesMessage& msg) {
    msgFromA = msg;
    ++offererEmissions;
  };
  PeerSessionCallbacks cbB;
  cbB.onLocalCandidates = [&](const CandidatesMessage& msg) { msgFromB = msg; };

  PeerSession offerer(1, 2, "PlayerB", true, false, "127.0.0.1", "127.0.0.1", portA, cbA);
  PeerSession answerer(2, 1, "PlayerA", false, false, "127.0.0.1", "127.0.0.1", portB, cbB);
  ASSERT_TRUE(offerer.Start({}));
  ASSERT_TRUE(answerer.Start({}));

  bool sentA = false;
  bool sentB = false;
  const auto deadline = std::chrono::steady_clock::now() + std::chrono::seconds(5);
  while (std::chrono::steady_clock::now() < deadline) {
    const auto now = std::chrono::steady_clock::now();
    offerer.Tick(now);
    answerer.Tick(now);
    if (!sentA && msgFromA.has_value()) {
      sentA = true;
      answerer.OnRemoteIceMsg(*msgFromA);
    }
    if (!sentB && msgFromB.has_value()) {
      sentB = true;
      offerer.OnRemoteIceMsg(*msgFromB);
    }
    if (offerer.IsConnected() && answerer.IsConnected()) {
      break;
    }
    std::this_thread::sleep_for(std::chrono::milliseconds(10));
  }
  ASSERT_TRUE(offerer.IsConnected());
  const int initialEmissions = offererEmissions;

  // Send a game datagram from B -> A and wait for A to receive it, refreshing keepalive.
  sockaddr_in dstB{};
  dstB.sin_family = AF_INET;
  inet_pton(AF_INET, "127.0.0.1", &dstB.sin_addr);
  dstB.sin_port = htons(answerer.LocalUdpPort());
  const std::string keepalivePayload = "keepalive-data";
  sendto(gameSockB, keepalivePayload.data(), static_cast<int>(keepalivePayload.size()), 0,
         reinterpret_cast<const sockaddr*>(&dstB), sizeof(dstB));

  const auto recvDeadline = std::chrono::steady_clock::now() + std::chrono::seconds(2);
  bool gotKeepalive = false;
  while (std::chrono::steady_clock::now() < recvDeadline) {
    answerer.PollUdpToIce();
    if (TryRecvUdp(gameSockA).ok) {
      gotKeepalive = true;
      break;
    }
    std::this_thread::sleep_for(std::chrono::milliseconds(5));
  }
  ASSERT_TRUE(gotKeepalive);

  // Advance Tick by 5s (well past initial connection, within 10s of the game datagram):
  // offerer must stay connected and must not restart.
  offerer.Tick(std::chrono::steady_clock::now() + std::chrono::seconds(5));
  EXPECT_TRUE(offerer.IsConnected());
  EXPECT_EQ(offererEmissions, initialEmissions);

  offerer.Close();
  answerer.Close();
  CloseSocket(gameSockA);
  CloseSocket(gameSockB);
}

TEST(PeerSessionTests, DuplicateMsSendsDelayedCopy)
{
  ASSERT_TRUE(SocketsInit());

  std::uint16_t portA = 0;
  std::uint16_t portB = 0;
  SocketHandle gameSockA = BindUdpLoopback("127.0.0.1", portA);
  SocketHandle gameSockB = BindUdpLoopback("127.0.0.1", portB);
  ASSERT_NE(gameSockA, kInvalidSocket);
  ASSERT_NE(gameSockB, kInvalidSocket);

  std::optional<CandidatesMessage> msgFromA;
  std::optional<CandidatesMessage> msgFromB;

  PeerSessionCallbacks cbA;
  cbA.onLocalCandidates = [&](const CandidatesMessage& msg) { msgFromA = msg; };
  PeerSessionCallbacks cbB;
  cbB.onLocalCandidates = [&](const CandidatesMessage& msg) { msgFromB = msg; };

  PeerSession offerer(1, 2, "PlayerB", true, false, "127.0.0.1", "127.0.0.1", portA, cbA, 15);
  PeerSession answerer(2, 1, "PlayerA", false, false, "127.0.0.1", "127.0.0.1", portB, cbB);
  ASSERT_TRUE(offerer.Start({}));
  ASSERT_TRUE(answerer.Start({}));

  bool sentA = false;
  bool sentB = false;
  const auto deadline = std::chrono::steady_clock::now() + std::chrono::seconds(5);
  while (std::chrono::steady_clock::now() < deadline) {
    const auto now = std::chrono::steady_clock::now();
    offerer.Tick(now);
    answerer.Tick(now);
    if (!sentA && msgFromA.has_value()) {
      sentA = true;
      answerer.OnRemoteIceMsg(*msgFromA);
    }
    if (!sentB && msgFromB.has_value()) {
      sentB = true;
      offerer.OnRemoteIceMsg(*msgFromB);
    }
    if (offerer.IsConnected() && answerer.IsConnected()) {
      break;
    }
    std::this_thread::sleep_for(std::chrono::milliseconds(10));
  }
  ASSERT_TRUE(offerer.IsConnected());

  sockaddr_in dst{};
  dst.sin_family = AF_INET;
  inet_pton(AF_INET, "127.0.0.1", &dst.sin_addr);
  dst.sin_port = htons(offerer.LocalUdpPort());
  const std::string payload = "dup-test";
  sendto(gameSockA, payload.data(), static_cast<int>(payload.size()), 0,
         reinterpret_cast<const sockaddr*>(&dst), sizeof(dst));

  int receivedCount = 0;
  const auto recvDeadline = std::chrono::steady_clock::now() + std::chrono::seconds(2);
  while (std::chrono::steady_clock::now() < recvDeadline && receivedCount < 2) {
    offerer.PollUdpToIce();
    offerer.Tick(std::chrono::steady_clock::now());
    answerer.Tick(std::chrono::steady_clock::now());
    const auto res = TryRecvUdp(gameSockB);
    if (res.ok && res.data == payload) {
      ++receivedCount;
    }
    std::this_thread::sleep_for(std::chrono::milliseconds(5));
  }
  EXPECT_EQ(receivedCount, 2);

  offerer.Close();
  answerer.Close();
  CloseSocket(gameSockA);
  CloseSocket(gameSockB);
}
