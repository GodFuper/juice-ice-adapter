#pragma once

#include <cstddef>
#include <cstdint>
#include <functional>
#include <mutex>
#include <string>
#include <vector>

struct juice_agent;

namespace native_ice::netlink
{
  enum class IceState
  {
    New = 0,
    Checking,
    Connected,
    Completed,
    Failed,
    Disconnected
  };

  const char* IceStateName(IceState state);

  struct IceServerConfig
  {
    std::string stunHost;
    std::uint16_t stunPort = 3478;
    std::string turnHost;
    std::uint16_t turnPort = 3478;
    std::string turnUsername;
    std::string turnPassword;
  };

  struct IceAgentCallbacks
  {
    std::function<void(IceState state)> onStateChanged;
    std::function<void(const std::string& candidateSdp)> onCandidate;
    std::function<void()> onGatheringDone;
    std::function<void(const std::uint8_t* data, std::size_t size)> onData;
  };

  // Thin RAII wrapper over libjuice's juice_agent_t for a single peer link.
  class IceAgent
  {
  public:
    IceAgent(bool offerer, bool forceRelay, std::string bindAddress, IceAgentCallbacks callbacks);
    ~IceAgent();

    IceAgent(const IceAgent&) = delete;
    IceAgent& operator=(const IceAgent&) = delete;

    bool Start(const std::vector<IceServerConfig>& servers);
    bool SetRemoteDescription(const std::string& sdp);
    bool AddRemoteCandidate(const std::string& candidateSdp);
    void SetRemoteGatheringDone();

    std::string LocalDescription() const;
    bool Send(const std::uint8_t* data, std::size_t size);
    void Close();

    // Internal dispatchers called by libjuice C callbacks.
    void DispatchStateChanged(IceState state);
    void DispatchCandidate(const char* sdp);
    void DispatchGatheringDone();
    void DispatchRecv(const char* data, std::size_t size);

  private:
    bool mOfferer = false;
    bool mForceRelay = false;
    std::string mBindAddress;
    IceAgentCallbacks mCallbacks;

    mutable std::mutex mMutex;
    juice_agent* mAgent = nullptr;
  };
} // namespace native_ice::netlink
