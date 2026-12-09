#include "bridge/Bridge.h"

#include <cstdlib>

int main(int argc, char** argv)
{
  using namespace native_ice::bridge;

  BridgeOptions options = ParseBridgeArgs(argc, argv);

  if (options.logPath.empty()) {
    if (const char* dir = std::getenv("LOG_DIR"); dir != nullptr && *dir != '\0') {
      options.logPath = std::string(dir) + "/juice-ice-adapter.log";
    }
  }

  Logger log(options.logPath);
  struct IceLogGuard
  {
    explicit IceLogGuard(Logger& logger)
    {
      native_ice::netlink::SetIceLogCallback([&logger](const std::string& msg) {
        logger.Write(msg);
      });
    }
    ~IceLogGuard()
    {
      native_ice::netlink::SetIceLogCallback(nullptr);
    }
  } iceLogGuard(log);

  if (!SocketsInit()) {
    log.Write("Socket initialization failed");
    return 1;
  }

  if (options.rpcPort == 0 || options.gpgnetPort == 0) {
    log.Write("Usage: juice-ice-adapter --id <id> --login <login> --rpc-port <port> --gpgnet-port <port>");
    return 2;
  }

  Bridge bridge(options, log);
  return bridge.Run();
}
