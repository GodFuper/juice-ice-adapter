#pragma once

#include <nlohmann/json.hpp>

#include <cstdint>
#include <deque>
#include <functional>
#include <string>
#include <vector>

namespace native_ice::bridge
{
  struct RpcCallbacks
  {
    std::function<void()> onQuit;
    std::function<void(const std::string& map)> onHostGame;
    std::function<void(const std::string& login, std::int64_t id)> onJoinGame;
    std::function<void(const std::string& login, std::int64_t id, bool offerer)> onConnectToPeer;
    std::function<void(std::int64_t id)> onDisconnectFromPeer;
    std::function<void(const std::string& mode)> onSetLobbyInitMode;
    std::function<void(const nlohmann::json& servers)> onSetIceServers;
    std::function<void(std::int64_t remoteId, const nlohmann::json& msg)> onIceMsg;
    std::function<void(const std::string& header, const nlohmann::json& args)> onSendToGpgNet;
    std::function<nlohmann::json()> onStatus;
    std::function<void(std::int64_t seconds)> onSetKeepSessionOnGameExit;
    std::function<nlohmann::json()> onPeerPorts;
  };

  class RpcProtocol
  {
  public:
    void OnClientConnected();
    void OnClientDisconnected();

    void HandleLine(const std::string& line, const RpcCallbacks& cb);
    void Notify(const std::string& method, const nlohmann::json& params);
    std::vector<std::string> DrainOutgoing();

    void NotifyConnectionStateChanged(const std::string& state);
    void NotifyGpgNetMessageReceived(const std::string& header, const nlohmann::json& args);
    void NotifyIceMsg(std::int64_t localId, std::int64_t remoteId, const nlohmann::json& candidatesMsg);
    void NotifyIceConnectionStateChanged(
      std::int64_t localId,
      std::int64_t remoteId,
      const std::string& state
    );
    void NotifyConnected(std::int64_t localId, std::int64_t remoteId, bool connected);

  private:
    void QueueResult(const nlohmann::json& id, const nlohmann::json& result);
    void QueueError(const nlohmann::json& id, int code, const std::string& message);

    bool mClientConnected = false;
    std::deque<std::string> mPendingNotifications;
    std::vector<std::string> mOutgoing;
  };
} // namespace native_ice::bridge
