#include "bridge/PeerSession.h"

#include <cstring>
#include <utility>

namespace native_ice::bridge
{
  std::vector<std::uint8_t> EncodeEchoPacket(std::uint64_t timestampMs)
  {
    std::vector<std::uint8_t> pkt(9);
    pkt[0] = static_cast<std::uint8_t>('e');
    for (int i = 0; i < 8; ++i) {
      pkt[1 + i] = static_cast<std::uint8_t>((timestampMs >> (56 - i * 8)) & 0xFFu);
    }
    return pkt;
  }

  bool IsEchoPacket(const std::uint8_t* data, std::size_t size)
  {
    return data != nullptr && size == 9 && data[0] == static_cast<std::uint8_t>('e');
  }

  PeerSession::PeerSession(
    std::int64_t localId,
    std::int64_t remoteId,
    std::string remoteLogin,
    bool offerer,
    bool forceRelay,
    std::string bindAddress,
    std::string gameAddress,
    std::uint16_t gameLobbyPort,
    PeerSessionCallbacks callbacks,
    int duplicateMs
  )
    : mLocalId(localId)
    , mRemoteId(remoteId)
    , mRemoteLogin(std::move(remoteLogin))
    , mOfferer(offerer)
    , mForceRelay(forceRelay)
    , mBindAddress(std::move(bindAddress))
    , mGameAddress(std::move(gameAddress))
    , mGameLobbyPort(gameLobbyPort)
    , mCallbacks(std::move(callbacks))
    , mDuplicateMs(duplicateMs > 500 ? 500 : duplicateMs)
  {
    std::uint16_t ephemeralPort = 0;
    mUdp = BindUdpLoopback(mGameAddress, ephemeralPort);
    mLocalUdpPort = ephemeralPort;

    mGameDest.sin_family = AF_INET;
    if (mGameAddress.empty() || inet_pton(AF_INET, mGameAddress.c_str(), &mGameDest.sin_addr) != 1) {
      mGameDest.sin_addr.s_addr = htonl(INADDR_LOOPBACK);
    }
    mGameDest.sin_port = htons(mGameLobbyPort);
  }

  PeerSession::~PeerSession()
  {
    Close();
  }

  bool PeerSession::Start(const std::vector<netlink::IceServerConfig>& servers)
  {
    if (mUdp == kInvalidSocket || mLocalUdpPort == 0) {
      return false;
    }
    mServers = servers;
    const auto now = std::chrono::steady_clock::now();
    mLastEchoSent = now;
    mLastEchoReply = now;
    mLastRestart = now;
    return CreateAndStartAgent();
  }

  std::shared_ptr<netlink::IceAgent> PeerSession::GetAgent() const
  {
    std::lock_guard lock(mAgentMutex);
    return mAgent;
  }

  bool PeerSession::CreateAndStartAgent()
  {
    std::shared_ptr<netlink::IceAgent> oldAgent;
    {
      std::lock_guard lock(mAgentMutex);
      oldAgent = std::move(mAgent);
    }
    if (oldAgent) {
      oldAgent->Close();
      oldAgent.reset();
    }

    {
      std::lock_guard lock(mEventMutex);
      mPendingStates.clear();
      mPendingGatheringDone = false;
    }
    mSawEchoReply.store(false);

    netlink::IceAgentCallbacks cb;
    cb.onStateChanged = [this](netlink::IceState state) {
      std::lock_guard lock(mEventMutex);
      mPendingStates.push_back(state);
    };
    cb.onGatheringDone = [this]() {
      std::lock_guard lock(mEventMutex);
      mPendingGatheringDone = true;
    };
    cb.onData = [this](const std::uint8_t* data, std::size_t size) {
      OnIceData(data, size);
    };

    auto newAgent = std::make_shared<netlink::IceAgent>(mBindAddress, std::move(cb));
    {
      std::lock_guard lock(mAgentMutex);
      mAgent = newAgent;
    }
    if (!newAgent->Start(mServers)) {
      std::lock_guard lock(mAgentMutex);
      if (mAgent == newAgent) {
        mAgent.reset();
      }
      return false;
    }
    return true;
  }

  void PeerSession::RestartAgent(std::chrono::steady_clock::time_point now)
  {
    mLastRestart = now;
    mLastEchoSent = now;
    mLastEchoReply = now;
    mPendingDuplicates.clear();
    mState = netlink::IceState::New;
    if (mConnected) {
      mConnected = false;
      if (mCallbacks.onConnectedChanged) {
        mCallbacks.onConnectedChanged(false);
      }
    }
    CreateAndStartAgent();
  }

  void PeerSession::OnRemoteIceMsg(const netlink::CandidatesMessage& msg)
  {
    if (!mOfferer && !mRemoteUfrag.empty() && !msg.ufrag.empty() && msg.ufrag != mRemoteUfrag) {
      RestartAgent(std::chrono::steady_clock::now());
    }
    if (!msg.ufrag.empty()) {
      mRemoteUfrag = msg.ufrag;
    }
    const auto agent = GetAgent();
    if (!agent) {
      return;
    }
    const std::string sdp = netlink::BuildRemoteSdp(msg, mForceRelay);
    agent->SetRemoteDescription(sdp);
    agent->SetRemoteGatheringDone();
  }

  void PeerSession::OnIceData(const std::uint8_t* data, std::size_t size)
  {
    if (data == nullptr || size == 0) {
      return;
    }
    if (IsEchoPacket(data, size)) {
      if (!mOfferer) {
        if (const auto agent = GetAgent()) {
          agent->Send(data, size);
        }
      } else {
        mSawEchoReply.store(true);
      }
      return;
    }

    if (size > 1 && data[0] == static_cast<std::uint8_t>('d') && mUdp != kInvalidSocket) {
      if (mOfferer) {
        mSawEchoReply.store(true);
      }
      sendto(
        mUdp,
        reinterpret_cast<const char*>(data + 1),
        static_cast<int>(size - 1),
        0,
        reinterpret_cast<const sockaddr*>(&mGameDest),
        sizeof(mGameDest)
      );
    }
  }

  void PeerSession::PollUdpToIce()
  {
    const auto agent = GetAgent();
    if (mUdp == kInvalidSocket || !agent) {
      return;
    }
    std::uint8_t buf[65536];
    buf[0] = static_cast<std::uint8_t>('d');
    while (true) {
      sockaddr_in from{};
      socklen_t fromLen = sizeof(from);
      const int n = recvfrom(
        mUdp,
        reinterpret_cast<char*>(buf + 1),
        static_cast<int>(sizeof(buf) - 1),
        0,
        reinterpret_cast<sockaddr*>(&from),
        &fromLen
      );
      if (n < 0) {
        if (WouldBlock()) {
          break;
        }
        break;
      }
      if (n > 0) {
        const std::size_t pktSize = static_cast<std::size_t>(n) + 1;
        agent->Send(buf, pktSize);
        if (mDuplicateMs >= 0 && mConnected && !mUsingRelay) {
          if (mDuplicateMs == 0) {
            agent->Send(buf, pktSize);
          } else if (mPendingDuplicates.size() < 256) {
            mPendingDuplicates.push_back({
              std::chrono::steady_clock::now() + std::chrono::milliseconds(mDuplicateMs),
              std::vector<std::uint8_t>(buf, buf + pktSize)
            });
          }
        }
      }
    }
  }

  void PeerSession::Tick(std::chrono::steady_clock::time_point now)
  {
    std::vector<netlink::IceState> states;
    bool gatheringDone = false;
    {
      std::lock_guard lock(mEventMutex);
      states.swap(mPendingStates);
      gatheringDone = mPendingGatheringDone;
      mPendingGatheringDone = false;
    }

    for (const auto state : states) {
      mState = state;
      if (mCallbacks.onIceStateChanged) {
        mCallbacks.onIceStateChanged(state);
      }
      const bool nowConnected = (state == netlink::IceState::Connected || state == netlink::IceState::Completed);
      if (nowConnected != mConnected) {
        mConnected = nowConnected;
        if (mConnected) {
          mLastEchoSent = now;
          mLastEchoReply = now;
          const auto agent = GetAgent();
          mUsingRelay = mForceRelay || (agent && agent->IsUsingRelay());
        } else {
          mUsingRelay = false;
        }
        if (mCallbacks.onConnectedChanged) {
          mCallbacks.onConnectedChanged(mConnected);
        }
      }
      if (mOfferer && state == netlink::IceState::Failed &&
          (now - mLastRestart >= std::chrono::seconds(2)))
      {
        RestartAgent(now);
        return;
      }
    }

    if (const auto agent = GetAgent(); gatheringDone && agent) {
      const std::string localSdp = agent->LocalDescription();
      const auto msg = netlink::ParseLocalSdp(mLocalId, mRemoteId, localSdp, mForceRelay);
      if (msg.has_value() && mCallbacks.onLocalCandidates) {
        mCallbacks.onLocalCandidates(*msg);
      }
    }

    if (mSawEchoReply.exchange(false)) {
      mLastEchoReply = now;
    }

    if (const auto agent = GetAgent(); mOfferer && mConnected && agent) {
      if (now - mLastEchoSent >= std::chrono::seconds(1)) {
        mLastEchoSent = now;
        const auto ms = static_cast<std::uint64_t>(
          std::chrono::duration_cast<std::chrono::milliseconds>(now.time_since_epoch()).count()
        );
        const auto echo = EncodeEchoPacket(ms);
        agent->Send(echo.data(), echo.size());
      }
      if (now - mLastEchoReply >= std::chrono::seconds(10)) {
        RestartAgent(now);
      }
    }

    if (const auto agent = GetAgent(); mConnected && !mUsingRelay && agent) {
      while (!mPendingDuplicates.empty() && mPendingDuplicates.front().sendAt <= now) {
        const auto& dup = mPendingDuplicates.front();
        agent->Send(dup.pkt.data(), dup.pkt.size());
        mPendingDuplicates.pop_front();
      }
    } else if (!mConnected || mUsingRelay) {
      mPendingDuplicates.clear();
    }
  }

  void PeerSession::Close()
  {
    mPendingDuplicates.clear();
    // Destroy IceAgent first so libjuice's worker thread stops before closing mUdp or destroying queues.
    std::shared_ptr<netlink::IceAgent> agent;
    {
      std::lock_guard lock(mAgentMutex);
      agent = std::move(mAgent);
    }
    if (agent) {
      agent->Close();
      agent.reset();
    }
    CloseSocket(mUdp);
  }
} // namespace native_ice::bridge
