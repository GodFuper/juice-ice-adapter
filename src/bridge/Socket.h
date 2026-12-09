#pragma once

#include <atomic>
#include <cstdint>
#include <string>

#ifdef _WIN32
#include <winsock2.h>
#include <ws2tcpip.h>
#include <mswsock.h>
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

  inline int LastSocketError()
  {
#ifdef _WIN32
    return WSAGetLastError();
#else
    return errno;
#endif
  }

  inline bool IsWouldBlockError(int err)
  {
#ifdef _WIN32
    return err == WSAEWOULDBLOCK;
#else
    return err == EWOULDBLOCK || err == EAGAIN;
#endif
  }

  inline bool IsTransientUdpError(int err)
  {
#ifdef _WIN32
    return err == WSAECONNRESET || err == WSAEMSGSIZE || err == WSAEINTR;
#else
    return err == ECONNREFUSED || err == EINTR;
#endif
  }

  inline bool WouldBlock()
  {
    const int err = LastSocketError();
#ifdef _WIN32
    return err == WSAEWOULDBLOCK || err == WSAEINTR;
#else
    return err == EWOULDBLOCK || err == EAGAIN || err == EINTR;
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

#ifdef _WIN32
    // Prevent ICMP Port Unreachable on loopback from failing subsequent recvfrom() with WSAECONNRESET.
    BOOL newBehavior = FALSE;
    DWORD bytesReturned = 0;
    WSAIoctl(s, SIO_UDP_CONNRESET, &newBehavior, sizeof(newBehavior), nullptr, 0, &bytesReturned, nullptr, nullptr);
#endif

    sockaddr_in actual{};
    socklen_t len = sizeof(actual);
    if (getsockname(s, reinterpret_cast<sockaddr*>(&actual), &len) == 0) {
      port = ntohs(actual.sin_port);
    }
    return s;
  }

  class WakeupChannel
  {
  public:
    WakeupChannel() = default;
    ~WakeupChannel() { Close(); }

    WakeupChannel(const WakeupChannel&) = delete;
    WakeupChannel& operator=(const WakeupChannel&) = delete;

    bool Open()
    {
      if (mRead != kInvalidSocket) {
        return true;
      }
#ifdef _WIN32
      SocketHandle s = socket(AF_INET, SOCK_DGRAM, IPPROTO_UDP);
      if (s == kInvalidSocket) {
        return false;
      }
      sockaddr_in addr{};
      addr.sin_family = AF_INET;
      addr.sin_addr.s_addr = htonl(INADDR_LOOPBACK);
      addr.sin_port = 0;
      if (bind(s, reinterpret_cast<const sockaddr*>(&addr), sizeof(addr)) != 0) {
        CloseSocket(s);
        return false;
      }
      socklen_t len = sizeof(addr);
      if (getsockname(s, reinterpret_cast<sockaddr*>(&addr), &len) != 0 ||
          connect(s, reinterpret_cast<const sockaddr*>(&addr), sizeof(addr)) != 0 ||
          !SetNonBlocking(s)) {
        CloseSocket(s);
        return false;
      }
      BOOL newBehavior = FALSE;
      DWORD bytesReturned = 0;
      WSAIoctl(s, SIO_UDP_CONNRESET, &newBehavior, sizeof(newBehavior), nullptr, 0, &bytesReturned, nullptr, nullptr);
      mRead = s;
      mWrite.store(s, std::memory_order_release);
      return true;
#else
      int fds[2]{-1, -1};
      if (pipe(fds) != 0) {
        return false;
      }
      if (!SetNonBlocking(fds[0]) || !SetNonBlocking(fds[1])) {
        close(fds[0]);
        close(fds[1]);
        return false;
      }
      fcntl(fds[0], F_SETFD, FD_CLOEXEC);
      fcntl(fds[1], F_SETFD, FD_CLOEXEC);
      mRead = fds[0];
      mWrite.store(fds[1], std::memory_order_release);
      return true;
#endif
    }

    void Signal()
    {
      const SocketHandle w = mWrite.load(std::memory_order_acquire);
      if (w == kInvalidSocket) {
        return;
      }
      const char byte = 1;
#ifdef _WIN32
      send(w, &byte, 1, 0);
#else
      const auto ignored = write(w, &byte, 1);
      (void)ignored;
#endif
    }

    void Drain()
    {
      if (mRead == kInvalidSocket) {
        return;
      }
      char buf[64];
      while (true) {
#ifdef _WIN32
        const int n = recv(mRead, buf, sizeof(buf), 0);
#else
        const ssize_t n = read(mRead, buf, sizeof(buf));
#endif
        if (n <= 0) {
          break;
        }
      }
    }

    void Close()
    {
      SocketHandle w = mWrite.exchange(kInvalidSocket, std::memory_order_acq_rel);
      if (mRead != kInvalidSocket) {
#ifdef _WIN32
        CloseSocket(mRead);
        (void)w;
#else
        CloseSocket(mRead);
        if (w != kInvalidSocket) {
          CloseSocket(w);
        }
#endif
      }
    }

    SocketHandle ReadHandle() const { return mRead; }

  private:
    SocketHandle mRead = kInvalidSocket;
    std::atomic<SocketHandle> mWrite{kInvalidSocket};
  };
} // namespace native_ice::bridge
