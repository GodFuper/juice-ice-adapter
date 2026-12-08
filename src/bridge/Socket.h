#pragma once

#include <cstdint>
#include <string>

#ifdef _WIN32
#include <winsock2.h>
#include <ws2tcpip.h>
#else
#include <arpa/inet.h>
#include <errno.h>
#include <fcntl.h>
#include <netinet/in.h>
#include <netinet/tcp.h>
#include <poll.h>
#include <sys/socket.h>
#include <unistd.h>
#endif

namespace native_ice::bridge
{
#ifdef _WIN32
  using SocketHandle = SOCKET;
  constexpr SocketHandle kInvalidSocket = INVALID_SOCKET;
#else
  using SocketHandle = int;
  constexpr SocketHandle kInvalidSocket = -1;
#endif

  inline bool SocketsInit()
  {
#ifdef _WIN32
    WSADATA data{};
    return WSAStartup(MAKEWORD(2, 2), &data) == 0;
#else
    return true;
#endif
  }

  inline void CloseSocket(SocketHandle& s)
  {
    if (s == kInvalidSocket) {
      return;
    }
#ifdef _WIN32
    closesocket(s);
#else
    close(s);
#endif
    s = kInvalidSocket;
  }

  inline bool SetNonBlocking(SocketHandle s)
  {
#ifdef _WIN32
    u_long mode = 1;
    return ioctlsocket(s, FIONBIO, &mode) == 0;
#else
    const int flags = fcntl(s, F_GETFL, 0);
    return flags >= 0 && fcntl(s, F_SETFL, flags | O_NONBLOCK) == 0;
#endif
  }

  inline bool WouldBlock()
  {
#ifdef _WIN32
    const int err = WSAGetLastError();
    return err == WSAEWOULDBLOCK || err == WSAEINTR;
#else
    return errno == EWOULDBLOCK || errno == EAGAIN || errno == EINTR;
#endif
  }

  inline SocketHandle ListenTcpLoopback(std::uint16_t port)
  {
    SocketHandle s = socket(AF_INET, SOCK_STREAM, IPPROTO_TCP);
    if (s == kInvalidSocket) {
      return kInvalidSocket;
    }
    int opt = 1;
#ifdef _WIN32
    setsockopt(s, SOL_SOCKET, SO_EXCLUSIVEADDRUSE, reinterpret_cast<const char*>(&opt), sizeof(opt));
#else
    setsockopt(s, SOL_SOCKET, SO_REUSEADDR, reinterpret_cast<const char*>(&opt), sizeof(opt));
#endif

    sockaddr_in addr{};
    addr.sin_family = AF_INET;
    addr.sin_addr.s_addr = htonl(INADDR_LOOPBACK);
    addr.sin_port = htons(port);

    if (bind(s, reinterpret_cast<const sockaddr*>(&addr), sizeof(addr)) != 0 ||
        listen(s, 4) != 0 ||
        !SetNonBlocking(s)) {
      CloseSocket(s);
      return kInvalidSocket;
    }
    return s;
  }

  inline SocketHandle BindUdpLoopback(const std::string& ip, std::uint16_t& port)
  {
    SocketHandle s = socket(AF_INET, SOCK_DGRAM, IPPROTO_UDP);
    if (s == kInvalidSocket) {
      return kInvalidSocket;
    }
    sockaddr_in addr{};
    addr.sin_family = AF_INET;
    if (ip.empty() || inet_pton(AF_INET, ip.c_str(), &addr.sin_addr) != 1) {
      addr.sin_addr.s_addr = htonl(INADDR_LOOPBACK);
    }
    addr.sin_port = htons(port);

    if (bind(s, reinterpret_cast<const sockaddr*>(&addr), sizeof(addr)) != 0 || !SetNonBlocking(s)) {
      CloseSocket(s);
      return kInvalidSocket;
    }

    sockaddr_in actual{};
    socklen_t len = sizeof(actual);
    if (getsockname(s, reinterpret_cast<sockaddr*>(&actual), &len) == 0) {
      port = ntohs(actual.sin_port);
    }
    return s;
  }
} // namespace native_ice::bridge
