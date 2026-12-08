#include "netlink/IceAgent.h"

#include <juice/juice.h>

#include <utility>

namespace native_ice::netlink
{
  namespace
  {
    IceState MapJuiceState(juice_state_t state)
    {
      switch (state) {
        case JUICE_STATE_DISCONNECTED: return IceState::Disconnected;
        case JUICE_STATE_GATHERING:    return IceState::New;
        case JUICE_STATE_CONNECTING:   return IceState::Checking;
        case JUICE_STATE_CONNECTED:    return IceState::Connected;
        case JUICE_STATE_COMPLETED:    return IceState::Completed;
        case JUICE_STATE_FAILED:       return IceState::Failed;
      }
      return IceState::Disconnected;
    }

    void OnJuiceStateChanged(juice_agent_t* /*agent*/, juice_state_t state, void* userPtr)
    {
      if (auto* self = static_cast<IceAgent*>(userPtr)) {
        self->DispatchStateChanged(MapJuiceState(state));
      }
    }

    void OnJuiceCandidate(juice_agent_t* /*agent*/, const char* sdp, void* userPtr)
    {
      if (auto* self = static_cast<IceAgent*>(userPtr)) {
        self->DispatchCandidate(sdp);
      }
    }

    void OnJuiceGatheringDone(juice_agent_t* /*agent*/, void* userPtr)
    {
      if (auto* self = static_cast<IceAgent*>(userPtr)) {
        self->DispatchGatheringDone();
      }
    }

    void OnJuiceRecv(juice_agent_t* /*agent*/, const char* data, std::size_t size, void* userPtr)
    {
      if (auto* self = static_cast<IceAgent*>(userPtr)) {
        self->DispatchRecv(data, size);
      }
    }
  } // namespace

  const char* IceStateName(IceState state)
  {
    switch (state) {
      case IceState::New:          return "New";
      case IceState::Checking:     return "Checking";
      case IceState::Connected:    return "Connected";
      case IceState::Completed:    return "Completed";
      case IceState::Failed:       return "Failed";
      case IceState::Disconnected: return "Disconnected";
    }
    return "Disconnected";
  }

  IceAgent::IceAgent(
    bool offerer,
    bool forceRelay,
    std::string bindAddress,
    IceAgentCallbacks callbacks
  )
    : mOfferer(offerer)
    , mForceRelay(forceRelay)
    , mBindAddress(std::move(bindAddress))
    , mCallbacks(std::move(callbacks))
  {
  }

  IceAgent::~IceAgent()
  {
    Close();
  }

  bool IceAgent::Start(const std::vector<IceServerConfig>& servers)
  {
    std::lock_guard lock(mMutex);
    if (mAgent != nullptr) {
      return false;
    }

    juice_config_t config{};
    config.concurrency_mode = JUICE_CONCURRENCY_MODE_THREAD;

    std::string selectedStunHost;
    std::uint16_t selectedStunPort = 3478;
    std::vector<juice_turn_server_t> turnServers;

    for (const auto& s : servers) {
      if (selectedStunHost.empty() && !s.stunHost.empty()) {
        selectedStunHost = s.stunHost;
        selectedStunPort = s.stunPort;
      }
      if (!s.turnHost.empty()) {
        juice_turn_server_t ts{};
        ts.host = s.turnHost.c_str();
        ts.port = s.turnPort;
        ts.username = s.turnUsername.c_str();
        ts.password = s.turnPassword.c_str();
        turnServers.push_back(ts);
      }
    }

    if (!selectedStunHost.empty()) {
      config.stun_server_host = selectedStunHost.c_str();
      config.stun_server_port = selectedStunPort;
    }
    if (!turnServers.empty()) {
      config.turn_servers = turnServers.data();
      config.turn_servers_count = static_cast<int>(turnServers.size());
    }
    if (!mBindAddress.empty()) {
      config.bind_address = mBindAddress.c_str();
    }

    config.cb_state_changed = &OnJuiceStateChanged;
    config.cb_candidate = &OnJuiceCandidate;
    config.cb_gathering_done = &OnJuiceGatheringDone;
    config.cb_recv = &OnJuiceRecv;
    config.user_ptr = this;

    mAgent = juice_create(&config);
    if (mAgent == nullptr) {
      return false;
    }

    return juice_gather_candidates(mAgent) == JUICE_ERR_SUCCESS;
  }

  bool IceAgent::SetRemoteDescription(const std::string& sdp)
  {
    std::lock_guard lock(mMutex);
    if (mAgent == nullptr) {
      return false;
    }
    return juice_set_remote_description(mAgent, sdp.c_str()) == JUICE_ERR_SUCCESS;
  }

  bool IceAgent::AddRemoteCandidate(const std::string& candidateSdp)
  {
    std::lock_guard lock(mMutex);
    if (mAgent == nullptr) {
      return false;
    }
    return juice_add_remote_candidate(mAgent, candidateSdp.c_str()) == JUICE_ERR_SUCCESS;
  }

  void IceAgent::SetRemoteGatheringDone()
  {
    std::lock_guard lock(mMutex);
    if (mAgent != nullptr) {
      juice_set_remote_gathering_done(mAgent);
    }
  }

  std::string IceAgent::LocalDescription() const
  {
    std::lock_guard lock(mMutex);
    if (mAgent == nullptr) {
      return {};
    }
    char buf[16384]{};
    if (juice_get_local_description(mAgent, buf, sizeof(buf)) != JUICE_ERR_SUCCESS) {
      return {};
    }
    return std::string(buf);
  }

  bool IceAgent::Send(const std::uint8_t* data, std::size_t size)
  {
    std::lock_guard lock(mMutex);
    if (mAgent == nullptr || data == nullptr || size == 0) {
      return false;
    }
    return juice_send(mAgent, reinterpret_cast<const char*>(data), size) == JUICE_ERR_SUCCESS;
  }

  void IceAgent::Close()
  {
    juice_agent* agent = nullptr;
    {
      std::lock_guard lock(mMutex);
      agent = mAgent;
      mAgent = nullptr;
    }
    if (agent != nullptr) {
      juice_destroy(agent);
    }
  }

  void IceAgent::DispatchStateChanged(IceState state)
  {
    if (mCallbacks.onStateChanged) {
      mCallbacks.onStateChanged(state);
    }
  }

  void IceAgent::DispatchCandidate(const char* sdp)
  {
    if (sdp != nullptr && mCallbacks.onCandidate) {
      mCallbacks.onCandidate(std::string(sdp));
    }
  }

  void IceAgent::DispatchGatheringDone()
  {
    if (mCallbacks.onGatheringDone) {
      mCallbacks.onGatheringDone();
    }
  }

  void IceAgent::DispatchRecv(const char* data, std::size_t size)
  {
    if (data != nullptr && size > 0 && mCallbacks.onData) {
      mCallbacks.onData(reinterpret_cast<const std::uint8_t*>(data), size);
    }
  }
} // namespace native_ice::netlink
