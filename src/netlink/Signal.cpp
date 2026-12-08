#include "netlink/Signal.h"

#include <algorithm>
#include <cctype>
#include <sstream>

namespace native_ice::netlink
{
  namespace
  {
    std::string ToLowerAscii(std::string s)
    {
      for (char& ch : s) {
        ch = static_cast<char>(std::tolower(static_cast<unsigned char>(ch)));
      }
      return s;
    }

    std::string SdpTypeToFafType(const std::string& sdpType)
    {
      const std::string lower = ToLowerAscii(sdpType);
      if (lower == "host")  return "HOST_CANDIDATE";
      if (lower == "srflx") return "SERVER_REFLEXIVE_CANDIDATE";
      if (lower == "prflx") return "PEER_REFLEXIVE_CANDIDATE";
      if (lower == "relay") return "RELAYED_CANDIDATE";
      return sdpType;
    }

    std::string FafTypeToSdpType(const std::string& fafType)
    {
      if (fafType == "HOST_CANDIDATE")             return "host";
      if (fafType == "SERVER_REFLEXIVE_CANDIDATE") return "srflx";
      if (fafType == "PEER_REFLEXIVE_CANDIDATE")   return "prflx";
      if (fafType == "RELAYED_CANDIDATE")          return "relay";
      return ToLowerAscii(fafType);
    }

    bool IsRelayed(const Candidate& c)
    {
      return c.type == "RELAYED_CANDIDATE" || ToLowerAscii(c.type) == "relay";
    }

    std::string TrimCr(std::string line)
    {
      while (!line.empty() && (line.back() == '\r' || line.back() == '\n')) {
        line.pop_back();
      }
      return line;
    }

    void ParseUrlIntoServer(
      const std::string& rawUrl,
      const std::string& username,
      const std::string& credential,
      std::vector<IceServerConfig>& out
    )
    {
      const auto colonPos = rawUrl.find(':');
      if (colonPos == std::string::npos) {
        return;
      }
      const std::string scheme = ToLowerAscii(rawUrl.substr(0, colonPos));
      std::string rest = rawUrl.substr(colonPos + 1);
      if (rest.rfind("//", 0) == 0) {
        rest = rest.substr(2);
      }
      const auto queryPos = rest.find('?');
      if (queryPos != std::string::npos) {
        rest = rest.substr(0, queryPos);
      }

      std::string host = rest;
      std::uint16_t port = (scheme == "turns" || scheme == "stuns") ? 5349 : 3478;

      auto parsePortStr = [&](const std::string& portStr) {
        if (portStr.empty()) {
          return;
        }
        try {
          const int parsedPort = std::stoi(portStr);
          if (parsedPort > 0 && parsedPort <= 65535) {
            port = static_cast<std::uint16_t>(parsedPort);
          }
        } catch (...) {
        }
      };

      if (!rest.empty() && rest.front() == '[') {
        const auto closeBracket = rest.find(']');
        if (closeBracket != std::string::npos) {
          host = rest.substr(1, closeBracket - 1);
          if (closeBracket + 1 < rest.size() && rest[closeBracket + 1] == ':') {
            parsePortStr(rest.substr(closeBracket + 2));
          }
        }
      } else {
        const auto portColon = rest.rfind(':');
        if (portColon != std::string::npos) {
          host = rest.substr(0, portColon);
          parsePortStr(rest.substr(portColon + 1));
        }
      }

      if (host.empty()) {
        return;
      }

      IceServerConfig cfg;
      if (scheme == "stun" || scheme == "stuns") {
        cfg.stunHost = std::move(host);
        cfg.stunPort = port;
        out.push_back(std::move(cfg));
      } else if (scheme == "turn" || scheme == "turns") {
        cfg.turnHost = std::move(host);
        cfg.turnPort = port;
        cfg.turnUsername = username;
        cfg.turnPassword = credential;
        out.push_back(std::move(cfg));
      }
    }
  } // namespace

  std::optional<CandidatesMessage> ParseCandidatesJson(const nlohmann::json& j)
  {
    if (!j.is_object()) {
      return std::nullopt;
    }

    CandidatesMessage msg;
    msg.srcId = j.value("srcId", std::int64_t{0});
    msg.destId = j.value("destId", std::int64_t{0});
    msg.ufrag = j.value("ufrag", std::string{});
    msg.password = j.value("password", std::string{});

    if (j.contains("candidates") && j["candidates"].is_array()) {
      for (const auto& item : j["candidates"]) {
        if (!item.is_object()) {
          continue;
        }
        Candidate c;
        c.foundation = item.value("foundation", std::string{});
        c.protocol = item.value("protocol", std::string{"udp"});
        c.priority = item.value("priority", std::int64_t{0});
        c.ip = item.value("ip", std::string{});
        c.port = item.value("port", 0);
        c.type = item.value("type", std::string{});
        c.generation = item.value("generation", 0);
        c.id = item.value("id", std::string{});
        if (item.contains("relAddr") && item["relAddr"].is_string()) {
          const std::string addr = item["relAddr"].get<std::string>();
          if (!addr.empty()) {
            c.relAddr = addr;
          }
        }
        if (item.contains("relPort") && item["relPort"].is_number_integer()) {
          c.relPort = item["relPort"].get<int>();
        }
        msg.candidates.push_back(std::move(c));
      }
    }

    return msg;
  }

  nlohmann::json SerializeCandidatesJson(const CandidatesMessage& msg)
  {
    nlohmann::json candidatesJson = nlohmann::json::array();
    for (const auto& c : msg.candidates) {
      nlohmann::json item{
        {"foundation", c.foundation},
        {"protocol", c.protocol},
        {"priority", c.priority},
        {"ip", c.ip},
        {"port", c.port},
        {"type", c.type},
        {"generation", c.generation},
        {"id", c.id},
        {"relPort", c.relPort}
      };
      if (c.relAddr.has_value()) {
        item["relAddr"] = *c.relAddr;
      } else {
        item["relAddr"] = nullptr;
      }
      candidatesJson.push_back(std::move(item));
    }

    return nlohmann::json{
      {"srcId", msg.srcId},
      {"destId", msg.destId},
      {"ufrag", msg.ufrag},
      {"password", msg.password},
      {"candidates", std::move(candidatesJson)}
    };
  }

  std::string BuildRemoteSdp(const CandidatesMessage& msg, bool forceRelay)
  {
    std::ostringstream oss;
    oss << "a=ice-ufrag:" << msg.ufrag << "\r\n";
    oss << "a=ice-pwd:" << msg.password << "\r\n";

    for (const auto& c : msg.candidates) {
      if (forceRelay && !IsRelayed(c)) {
        continue;
      }
      const std::string sdpType = FafTypeToSdpType(c.type);
      oss << "a=candidate:" << c.foundation
          << " 1 "
          << (c.protocol.empty() ? "UDP" : c.protocol)
          << " " << c.priority
          << " " << c.ip
          << " " << c.port
          << " typ " << sdpType;

      if (c.relAddr.has_value() && !c.relAddr->empty() &&
          !(*c.relAddr == "0.0.0.0" && c.relPort == 0))
      {
        oss << " raddr " << *c.relAddr << " rport " << c.relPort;
      }
      oss << "\r\n";
    }

    return oss.str();
  }

  std::optional<CandidatesMessage> ParseLocalSdp(
    std::int64_t srcId,
    std::int64_t destId,
    const std::string& sdp,
    bool forceRelay
  )
  {
    CandidatesMessage msg;
    msg.srcId = srcId;
    msg.destId = destId;

    std::istringstream stream(sdp);
    std::string line;
    int candIndex = 0;

    while (std::getline(stream, line)) {
      line = TrimCr(std::move(line));
      if (line.rfind("a=ice-ufrag:", 0) == 0) {
        msg.ufrag = line.substr(12);
      } else if (line.rfind("a=ice-pwd:", 0) == 0) {
        msg.password = line.substr(10);
      } else if (line.rfind("a=candidate:", 0) == 0) {
        const std::string body = line.substr(12);
        std::istringstream ls(body);
        std::string foundation, component, protocol, priorityStr, ip, portStr, typKw, sdpType;
        if (!(ls >> foundation >> component >> protocol >> priorityStr >> ip >> portStr >> typKw >> sdpType)) {
          continue;
        }
        if (typKw != "typ") {
          continue;
        }

        Candidate c;
        c.foundation = foundation;
        c.protocol = ToLowerAscii(protocol);
        try {
          c.priority = std::stoll(priorityStr);
          c.port = std::stoi(portStr);
        } catch (...) {
          continue;
        }
        c.type = SdpTypeToFafType(sdpType);
        c.ip = ip;
        c.id = std::to_string(++candIndex);

        std::string key;
        while (ls >> key) {
          if (key == "raddr") {
            std::string raddr;
            if (ls >> raddr) {
              c.relAddr = raddr;
            }
          } else if (key == "rport") {
            std::string rportStr;
            if (ls >> rportStr) {
              try {
                c.relPort = std::stoi(rportStr);
              } catch (...) {
              }
            }
          } else if (key == "generation") {
            std::string genStr;
            if (ls >> genStr) {
              try {
                c.generation = std::stoi(genStr);
              } catch (...) {
              }
            }
          } else {
            std::string val;
            ls >> val;
          }
        }

        if (forceRelay && !IsRelayed(c)) {
          continue;
        }
        msg.candidates.push_back(std::move(c));
      }
    }

    if (msg.ufrag.empty() || msg.password.empty()) {
      return std::nullopt;
    }

    return msg;
  }

  std::vector<IceServerConfig> ParseIceServersJson(const nlohmann::json& serversArray)
  {
    std::vector<IceServerConfig> result;
    if (!serversArray.is_array()) {
      return result;
    }

    for (const auto& entry : serversArray) {
      if (!entry.is_object()) {
        continue;
      }
      const std::string username = entry.value("username", std::string{});
      const std::string credential = entry.value("credential", std::string{});

      if (entry.contains("urls")) {
        const auto& urls = entry["urls"];
        if (urls.is_string()) {
          ParseUrlIntoServer(urls.get<std::string>(), username, credential, result);
        } else if (urls.is_array()) {
          for (const auto& u : urls) {
            if (u.is_string()) {
              ParseUrlIntoServer(u.get<std::string>(), username, credential, result);
            }
          }
        }
      } else if (entry.contains("url") && entry["url"].is_string()) {
        ParseUrlIntoServer(entry["url"].get<std::string>(), username, credential, result);
      }
    }

    return result;
  }
} // namespace native_ice::netlink
