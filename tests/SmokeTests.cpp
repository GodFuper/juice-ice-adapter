#include <gtest/gtest.h>
#include <nlohmann/json.hpp>
#include "bridge/GpgNet.h"
#include "netlink/IceAgent.h"

TEST(SmokeTests, GpgNetRoundTrip)
{
  using namespace native_ice::bridge;
  GpgMessage msg;
  msg.command = "CreateLobby";
  msg.args = {std::int32_t{0}, std::int32_t{20000}, std::string{"Player"}, std::int32_t{42}};

  const auto bytes = EncodeGpgMessage(msg);
  GpgDecoder decoder;
  decoder.Feed(bytes.data(), bytes.size());

  GpgMessage out;
  ASSERT_TRUE(decoder.Pop(out));
  EXPECT_EQ(out.command, "CreateLobby");
  ASSERT_EQ(out.args.size(), 4u);
  EXPECT_EQ(std::get<std::int32_t>(out.args[1]), 20000);
  EXPECT_EQ(std::get<std::string>(out.args[2]), "Player");
}

TEST(SmokeTests, IceStateNamesMatchJavaAdapter)
{
  using namespace native_ice::netlink;
  EXPECT_STREQ(IceStateName(IceState::New), "New");
  EXPECT_STREQ(IceStateName(IceState::Checking), "Checking");
  EXPECT_STREQ(IceStateName(IceState::Connected), "Connected");
  EXPECT_STREQ(IceStateName(IceState::Completed), "Completed");
  EXPECT_STREQ(IceStateName(IceState::Failed), "Failed");
  EXPECT_STREQ(IceStateName(IceState::Disconnected), "Disconnected");
}
