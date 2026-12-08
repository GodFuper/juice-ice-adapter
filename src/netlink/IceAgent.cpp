#include "netlink/IceAgent.h"

#include <juice/juice.h>

#include <cstring>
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
    std::string bindAddress,
    IceAgentCallbacks callbacks
  )
    : mBindAddress(std::move(bindAddress))
    , mCallbacks(std::move(callbacks))
  {
  }

  IceAgent::~IceAgent()
  {
    Close();
  }

  bool IceAgent::Start(const std::vector<IceServerConfig>& servers)
  {
    {
      std::lock_guard lock(mMutex);
      if (mAgent != nullptr) {
        return false;
      }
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
    config.cb_gathering_done = &OnJuiceGatheringDone;
    config.cb_recv = &OnJuiceRecv;
    config.user_ptr = this;

    juice_agent* agent = juice_create(&config);
    if (agent == nullptr) {
      return false;
    }
    {
      std::lock_guard lock(mMutex);
      if (mAgent != nullptr) {
        juice_destroy(agent);
        return false;
      }
      mAgent = agent;
    }

    if (juice_gather_candidates(agent) != JUICE_ERR_SUCCESS) {
      {
        std::lock_guard lock(mMutex);
        if (mAgent == agent) {
          mAgent = nullptr;
        }
      }
      juice_destroy(agent);
      return false;
    }
    return true;
  }

  bool IceAgent::SetRemoteDescription(const std::string& sdp)
  {
    juice_agent* agent = nullptr;
    {
      std::lock_guard lock(mMutex);
      agent = mAgent;
    }
    if (agent == nullptr) {
      return false;
    }
    return juice_set_remote_description(agent, sdp.c_str()) == JUICE_ERR_SUCCESS;
  }

  bool IceAgent::AddRemoteCandidate(const std::string& candidateSdp)
  {
    juice_agent* agent = nullptr;
    {
      std::lock_guard lock(mMutex);
      agent = mAgent;
    }
    if (agent == nullptr) {
      return false;
    }
    return juice_add_remote_candidate(agent, candidateSdp.c_str()) == JUICE_ERR_SUCCESS;
  }

  void IceAgent::SetRemoteGatheringDone()
  {
    juice_agent* agent = nullptr;
    {
      std::lock_guard lock(mMutex);
      agent = mAgent;
    }
    if (agent != nullptr) {
      juice_set_remote_gathering_done(agent);
    }
  }

  std::string IceAgent::LocalDescription() const
  {
    juice_agent* agent = nullptr;
    {
      std::lock_guard lock(mMutex);
      agent = mAgent;
    }
    if (agent == nullptr) {
      return {};
    }
    char buf[16384]{};
    if (juice_get_local_description(agent, buf, sizeof(buf)) != JUICE_ERR_SUCCESS) {
      return {};
    }
    return std::string(buf);
  }

  bool IceAgent::IsUsingRelay() const
  {
    juice_agent* agent = nullptr;
    {
      std::lock_guard lock(mMutex);
      agent = mAgent;
    }
    if (agent == nullptr) {
      return false;
    }
    char local[512]{};
    char remote[512]{};
    if (juice_get_selected_candidates(agent, local, sizeof(local), remote, sizeof(remote)) != JUICE_ERR_SUCCESS) {
      return false;
    }
    return std::strstr(local, "typ relay") != nullptr || std::strstr(remote, "typ relay") != nullptr;
  }

  bool IceAgent::Send(const std::uint8_t* data, std::size_t size)
  {
    if (data == nullptr || size == 0) {
      return false;
    }
    juice_agent* agent = nullptr;
    {
      std::lock_guard lock(mMutex);
      agent = mAgent;
    }
    if (agent == nullptr) {
      return false;
    }
    return juice_send(agent, reinterpret_cast<const char*>(data), size) == JUICE_ERR_SUCCESS;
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
