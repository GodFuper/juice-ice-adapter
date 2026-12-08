#pragma once

#include "bridge/Socket.h"
#include "netlink/IceAgent.h"
#include "netlink/Signal.h"

#include <atomic>
#include <chrono>
#include <cstddef>
#include <cstdint>
#include <deque>
#include <functional>
#include <memory>
#include <mutex>
#include <string>
#include <vector>

namespace native_ice::bridge
{
  struct PeerSessionCallbacks
  {
    std::function<void(const netlink::CandidatesMessage& msg)> onLocalCandidates;
    std::function<void(netlink::IceState state)> onIceStateChanged;
    std::function<void(bool connected)> onConnectedChanged;
  };

  std::vector<std::uint8_t> EncodeEchoPacket(std::uint64_t timestampMs);
  bool IsEchoPacket(const std::uint8_t* data, std::size_t size);

  class PeerSession
  {
  public:
    PeerSession(
      std::int64_t localId,
      std::int64_t remoteId,
      std::string remoteLogin,
      bool offerer,
      bool forceRelay,
      std::string bindAddress,
      std::string gameAddress,
      std::uint16_t gameLobbyPort,
      PeerSessionCallbacks callbacks,
      int duplicateMs = -1
    );
    ~PeerSession();

    PeerSession(const PeerSession&) = delete;
    PeerSession& operator=(const PeerSession&) = delete;

    bool Start(const std::vector<netlink::IceServerConfig>& servers);
    void OnRemoteIceMsg(const netlink::CandidatesMessage& msg);
    void Tick(std::chrono::steady_clock::time_point now);
    void PollUdpToIce();

    std::uint16_t LocalUdpPort() const { return mLocalUdpPort; }
    SocketHandle UdpSocket() const { return mUdp; }
    bool IsConnected() const { return mConnected; }
    netlink::IceState State() const { return mState; }
    std::int64_t RemoteId() const { return mRemoteId; }
    const std::string& RemoteLogin() const { return mRemoteLogin; }
    bool IsOfferer() const { return mOfferer; }
    void Close();

  private:
    bool CreateAndStartAgent();
    void RestartAgent(std::chrono::steady_clock::time_point now);
    void OnIceData(const std::uint8_t* data, std::size_t size);
    std::shared_ptr<netlink::IceAgent> GetAgent() const;

    std::int64_t mLocalId = 0;
    std::int64_t mRemoteId = 0;
    std::string mRemoteLogin;
    bool mOfferer = false;
    bool mForceRelay = false;
    std::string mBindAddress;
    std::string mGameAddress;
    std::uint16_t mGameLobbyPort = 0;
    PeerSessionCallbacks mCallbacks;

    SocketHandle mUdp = kInvalidSocket;
    std::uint16_t mLocalUdpPort = 0;
    sockaddr_in mGameDest{};

    std::vector<netlink::IceServerConfig> mServers;
    mutable std::mutex mAgentMutex;
    std::shared_ptr<netlink::IceAgent> mAgent;

    std::mutex mEventMutex;
    std::vector<netlink::IceState> mPendingStates;
    bool mPendingGatheringDone = false;
    std::atomic<bool> mSawEchoReply{false};

    netlink::IceState mState = netlink::IceState::New;
    bool mConnected = false;
    bool mUsingRelay = false;
    int mDuplicateMs = -1;
    struct PendingDuplicate
    {
      std::chrono::steady_clock::time_point sendAt;
      std::vector<std::uint8_t> pkt;
    };
    std::deque<PendingDuplicate> mPendingDuplicates;
    std::string mRemoteUfrag;
    std::chrono::steady_clock::time_point mLastEchoSent{};
    std::chrono::steady_clock::time_point mLastEchoReply{};
    std::chrono::steady_clock::time_point mLastRestart{};
  };
} // namespace native_ice::bridge
