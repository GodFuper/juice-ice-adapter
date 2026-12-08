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
    PeerSessionCallbacks callbacks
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
    mServers = servers;
    const auto now = std::chrono::steady_clock::now();
    mLastEchoSent = now;
    mLastEchoReply = now;
    mLastRestart = now;
    return CreateAndStartAgent();
  }

  bool PeerSession::CreateAndStartAgent()
  {
    if (mAgent) {
      mAgent->Close();
      mAgent.reset();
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

    mAgent = std::make_unique<netlink::IceAgent>(mBindAddress, std::move(cb));
    return mAgent->Start(mServers);
  }

  void PeerSession::RestartAgent(std::chrono::steady_clock::time_point now)
  {
    mLastRestart = now;
    mLastEchoSent = now;
    mLastEchoReply = now;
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
    if (!mAgent) {
      return;
    }
    const std::string sdp = netlink::BuildRemoteSdp(msg, mForceRelay);
    mAgent->SetRemoteDescription(sdp);
    mAgent->SetRemoteGatheringDone();
  }

  void PeerSession::OnIceData(const std::uint8_t* data, std::size_t size)
  {
    if (data == nullptr || size == 0) {
      return;
    }
    if (IsEchoPacket(data, size)) {
      if (!mOfferer) {
        if (mAgent) {
          mAgent->Send(data, size);
        }
      } else {
        mSawEchoReply.store(true);
      }
      return;
    }

    if (size > 1 && data[0] == static_cast<std::uint8_t>('d') && mUdp != kInvalidSocket) {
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
    if (mUdp == kInvalidSocket || !mAgent) {
      return;
    }
    std::uint8_t buf[65536]{};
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
        mAgent->Send(buf, static_cast<std::size_t>(n) + 1);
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

    if (gatheringDone && mAgent) {
      const std::string localSdp = mAgent->LocalDescription();
      const auto msg = netlink::ParseLocalSdp(mLocalId, mRemoteId, localSdp, mForceRelay);
      if (msg.has_value() && mCallbacks.onLocalCandidates) {
        mCallbacks.onLocalCandidates(*msg);
      }
    }

    if (mSawEchoReply.exchange(false)) {
      mLastEchoReply = now;
    }

    if (mOfferer && mConnected && mAgent) {
      if (now - mLastEchoSent >= std::chrono::seconds(1)) {
        mLastEchoSent = now;
        const auto ms = static_cast<std::uint64_t>(
          std::chrono::duration_cast<std::chrono::milliseconds>(now.time_since_epoch()).count()
        );
        const auto echo = EncodeEchoPacket(ms);
        mAgent->Send(echo.data(), echo.size());
      }
      if (now - mLastEchoReply >= std::chrono::seconds(10)) {
        RestartAgent(now);
      }
    }
  }

  void PeerSession::Close()
  {
    // Destroy IceAgent first so libjuice's worker thread stops before closing mUdp or destroying queues.
    if (mAgent) {
      mAgent->Close();
      mAgent.reset();
    }
    CloseSocket(mUdp);
  }
} // namespace native_ice::bridge
