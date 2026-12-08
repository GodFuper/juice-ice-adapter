#include <gtest/gtest.h>
#include "netlink/Signal.h"

using namespace native_ice::netlink;

TEST(SignalTests, ParsesLocalSdpAndRoundTripsJson)
{
  const std::string sdp =
    "a=ice-ufrag:u123\r\n"
    "a=ice-pwd:p456\r\n"
    "a=candidate:1 1 UDP 2130706431 192.168.1.10 50001 typ host\r\n"
    "a=candidate:2 1 UDP 1694498815 203.0.113.5 61000 typ srflx raddr 192.168.1.10 rport 50001\r\n";

  const auto parsed = ParseLocalSdp(100, 200, sdp);
  ASSERT_TRUE(parsed.has_value());
  EXPECT_EQ(parsed->srcId, 100);
  EXPECT_EQ(parsed->destId, 200);
  EXPECT_EQ(parsed->ufrag, "u123");
  EXPECT_EQ(parsed->password, "p456");
  ASSERT_EQ(parsed->candidates.size(), 2u);
  EXPECT_EQ(parsed->candidates[0].type, "HOST_CANDIDATE");
  EXPECT_EQ(parsed->candidates[1].type, "SERVER_REFLEXIVE_CANDIDATE");
  ASSERT_TRUE(parsed->candidates[1].relAddr.has_value());
  EXPECT_EQ(*parsed->candidates[1].relAddr, "192.168.1.10");
  EXPECT_EQ(parsed->candidates[1].relPort, 50001);

  const auto json = SerializeCandidatesJson(*parsed);
  const auto reparsed = ParseCandidatesJson(json);
  ASSERT_TRUE(reparsed.has_value());
  EXPECT_EQ(reparsed->candidates.size(), 2u);
  const std::string rebuiltSdp = BuildRemoteSdp(*reparsed);
  EXPECT_NE(rebuiltSdp.find("a=ice-ufrag:u123"), std::string::npos);
  EXPECT_NE(rebuiltSdp.find("typ srflx raddr 192.168.1.10 rport 50001"), std::string::npos);
}

TEST(SignalTests, ForceRelayFiltersNonRelayedCandidates)
{
  const std::string sdp =
    "a=ice-ufrag:u1\r\n"
    "a=ice-pwd:p1\r\n"
    "a=candidate:1 1 UDP 2130706431 192.168.1.10 50001 typ host\r\n"
    "a=candidate:3 1 UDP 16777215 198.51.100.2 55000 typ relay raddr 203.0.113.5 rport 61000\r\n";

  const auto parsed = ParseLocalSdp(1, 2, sdp, true);
  ASSERT_TRUE(parsed.has_value());
  ASSERT_EQ(parsed->candidates.size(), 1u);
  EXPECT_EQ(parsed->candidates[0].type, "RELAYED_CANDIDATE");
}

TEST(SignalTests, HandlesZeroRelAddrGracefully)
{
  const std::string sdp =
    "a=ice-ufrag:u1\r\n"
    "a=ice-pwd:p1\r\n"
    "a=candidate:2 1 UDP 1694498815 203.0.113.5 61000 typ srflx raddr 0.0.0.0 rport 0\r\n";

  const auto parsed = ParseLocalSdp(1, 2, sdp);
  ASSERT_TRUE(parsed.has_value());
  ASSERT_EQ(parsed->candidates.size(), 1u);
  const std::string rebuilt = BuildRemoteSdp(*parsed);
  EXPECT_NE(rebuilt.find("typ srflx"), std::string::npos);
}

TEST(SignalTests, ParsesStunAndTurnServers)
{
  const auto j = nlohmann::json::parse(R"([
    {"urls": ["stun:stun.example.com:3478"]},
    {"urls": "turn:turn.example.com:3479?transport=udp", "username": "u", "credential": "p"}
  ])");
  const auto servers = ParseIceServersJson(j);
  ASSERT_EQ(servers.size(), 2u);
  EXPECT_EQ(servers[0].stunHost, "stun.example.com");
  EXPECT_EQ(servers[0].stunPort, 3478);
  EXPECT_EQ(servers[1].turnHost, "turn.example.com");
  EXPECT_EQ(servers[1].turnPort, 3479);
  EXPECT_EQ(servers[1].turnUsername, "u");
  EXPECT_EQ(servers[1].turnPassword, "p");
}

TEST(SignalTests, BuildRemoteSdpForceRelayFiltersNonRelayed)
{
  CandidatesMessage msg;
  msg.ufrag = "u1";
  msg.password = "p1";

  Candidate host;
  host.foundation = "1";
  host.protocol = "udp";
  host.priority = 2130706431;
  host.ip = "192.168.1.10";
  host.port = 50001;
  host.type = "HOST_CANDIDATE";

  Candidate relay;
  relay.foundation = "2";
  relay.protocol = "udp";
  relay.priority = 16777215;
  relay.ip = "198.51.100.2";
  relay.port = 55000;
  relay.type = "RELAYED_CANDIDATE";
  relay.relAddr = "203.0.113.5";
  relay.relPort = 61000;

  msg.candidates = {host, relay};

  const std::string sdp = BuildRemoteSdp(msg, true);
  EXPECT_EQ(sdp.find("typ host"), std::string::npos);
  EXPECT_NE(sdp.find("typ relay"), std::string::npos);
}

TEST(SignalTests, ParsesBracketedIpv6IceServerWithPort)
{
  const auto j = nlohmann::json::parse(R"([
    {"urls": ["stun:[::1]:3478", "turn:[2001:db8::1]:3479", "stun:[::1]"]}
  ])");
  const auto servers = ParseIceServersJson(j);
  ASSERT_EQ(servers.size(), 3u);
  EXPECT_EQ(servers[0].stunHost, "::1");
  EXPECT_EQ(servers[0].stunPort, 3478);
  EXPECT_EQ(servers[1].turnHost, "2001:db8::1");
  EXPECT_EQ(servers[1].turnPort, 3479);
  EXPECT_EQ(servers[2].stunHost, "::1");
  EXPECT_EQ(servers[2].stunPort, 3478);
}

TEST(SignalTests, RejectsMalformedCandidatesAndSdpInputs)
{
  EXPECT_FALSE(ParseCandidatesJson("{not-json").has_value());
  EXPECT_FALSE(ParseCandidatesJson(R"({"srcId":1,"destId":2})").has_value());
  EXPECT_FALSE(ParseLocalSdp(1, 2, "v=0\r\no=- 0 0 IN IP4 127.0.0.1\r\n", false).has_value());

  const std::string badCandSdp =
    "a=ice-ufrag:u1\r\n"
    "a=ice-pwd:p1\r\n"
    "a=candidate:malformed\r\n";
  const auto parsed = ParseLocalSdp(1, 2, badCandSdp, false);
  ASSERT_TRUE(parsed.has_value());
  EXPECT_TRUE(parsed->candidates.empty());

  EXPECT_TRUE(ParseIceServersJson(nlohmann::json::object()).empty());
  EXPECT_TRUE(ParseIceServersJson(nlohmann::json::parse(R"([{"urls":["invalid://host"]}])")).empty());
}
