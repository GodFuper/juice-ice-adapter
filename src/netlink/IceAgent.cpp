#include "netlink/IceAgent.h"

#include <juice/juice.h>

#include <cstdlib>
#include <cstring>
#include <sstream>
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

    std::mutex gLogMutex;
    std::function<void(const std::string&)> gLogCallback;

    const char* JuiceLogLevelName(juice_log_level_t level)
    {
      switch (level) {
        case JUICE_LOG_LEVEL_VERBOSE: return "VERBOSE";
        case JUICE_LOG_LEVEL_DEBUG:   return "DEBUG";
        case JUICE_LOG_LEVEL_INFO:    return "INFO";
        case JUICE_LOG_LEVEL_WARN:    return "WARN";
        case JUICE_LOG_LEVEL_ERROR:   return "ERROR";
        case JUICE_LOG_LEVEL_FATAL:   return "FATAL";
        case JUICE_LOG_LEVEL_NONE:    return "NONE";
      }
      return "UNKNOWN";
    }

    void OnJuiceLog(juice_log_level_t level, const char* message)
    {
      std::function<void(const std::string&)> cb;
      {
        std::lock_guard lock(gLogMutex);
        cb = gLogCallback;
      }
      if (cb && message != nullptr) {
        std::string text(message);
        while (!text.empty() && (text.back() == '\n' || text.back() == '\r')) {
          text.pop_back();
        }
        cb(std::string("libjuice [") + JuiceLogLevelName(level) + "] " + text);
      }
    }
  } // namespace

  void SetIceLogCallback(std::function<void(const std::string&)> cb)
  {
    const bool hasCb = static_cast<bool>(cb);
    {
      std::lock_guard lock(gLogMutex);
      gLogCallback = std::move(cb);
    }
    if (hasCb) {
      juice_log_level_t level = JUICE_LOG_LEVEL_WARN;
      if (const char* env = std::getenv("JUICE_LOG_LEVEL")) {
        if (std::strcmp(env, "VERBOSE") == 0) level = JUICE_LOG_LEVEL_VERBOSE;
        else if (std::strcmp(env, "DEBUG") == 0) level = JUICE_LOG_LEVEL_DEBUG;
        else if (std::strcmp(env, "INFO") == 0) level = JUICE_LOG_LEVEL_INFO;
      }
      juice_set_log_level(level);
      juice_set_log_handler(&OnJuiceLog);
    } else {
      juice_set_log_handler(nullptr);
    }
  }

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

  SelectedIceEndpoints SelectIceEndpoints(const std::vector<IceServerConfig>& servers, bool forceRelay)
  {
    SelectedIceEndpoints selected;
    for (const auto& s : servers) {
      if (selected.stunHost.empty() && !s.stunHost.empty()) {
        selected.stunHost = s.stunHost;
        selected.stunPort = s.stunPort;
      }
      if (!s.turnHost.empty()) {
        selected.turnServers.push_back(s);
      }
    }
    if (forceRelay && !selected.turnServers.empty()) {
      selected.stunHost.clear();
      selected.stunPort = 3478;
    } else if (!forceRelay && selected.stunHost.empty() && !selected.turnServers.empty()) {
      // A TURN server answers STUN Binding requests too when no explicit STUN URL was provided.
      selected.stunHost = selected.turnServers[0].turnHost;
      selected.stunPort = selected.turnServers[0].turnPort;
    }
    return selected;
  }

  bool IceAgent::Start(const std::vector<IceServerConfig>& servers, bool forceRelay)
  {
    {
      std::lock_guard lock(mMutex);
      if (mAgent != nullptr) {
        return false;
      }
    }

    juice_config_t config{};
    config.concurrency_mode = JUICE_CONCURRENCY_MODE_THREAD;

    const SelectedIceEndpoints selected = SelectIceEndpoints(servers, forceRelay);
    std::vector<juice_turn_server_t> turnServers;
    turnServers.reserve(selected.turnServers.size());
    for (const auto& s : selected.turnServers) {
      juice_turn_server_t ts{};
      ts.host = s.turnHost.c_str();
      ts.port = s.turnPort;
      ts.username = s.turnUsername.c_str();
      ts.password = s.turnPassword.c_str();
      turnServers.push_back(ts);
    }

    if (!selected.stunHost.empty()) {
      config.stun_server_host = selected.stunHost.c_str();
      config.stun_server_port = selected.stunPort;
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

  namespace
  {
    void ParseCandidateSummary(const char* sdp, std::string& outAddress, std::string& outType)
    {
      if (sdp == nullptr || *sdp == '\0') {
        return;
      }
      std::string line(sdp);
      if (line.rfind("a=candidate:", 0) == 0) {
        line.erase(0, 12);
      }
      std::istringstream iss(line);
      std::string foundation, component, protocol, priority, ip, port, typKw, type;
      if (iss >> foundation >> component >> protocol >> priority >> ip >> port >> typKw >> type) {
        if (typKw == "typ") {
          outAddress = ip + ":" + port;
          outType = type;
        }
      }
    }
  } // namespace

  SelectedCandidatePair IceAgent::SelectedCandidates() const
  {
    SelectedCandidatePair pair;
    juice_agent* agent = nullptr;
    {
      std::lock_guard lock(mMutex);
      agent = mAgent;
    }
    if (agent == nullptr) {
      return pair;
    }
    char local[512]{};
    char remote[512]{};
    if (juice_get_selected_candidates(agent, local, sizeof(local), remote, sizeof(remote)) != JUICE_ERR_SUCCESS) {
      return pair;
    }
    ParseCandidateSummary(local, pair.localAddress, pair.localType);
    ParseCandidateSummary(remote, pair.remoteAddress, pair.remoteType);
    return pair;
  }

  bool IceAgent::IsUsingRelay() const
  {
    const SelectedCandidatePair pair = SelectedCandidates();
    return pair.localType == "relay" || pair.remoteType == "relay";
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
