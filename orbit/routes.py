"""Build only permitted transports. Incoming DNS and routing never enter client profiles."""
import base64
import ipaddress
import json
import re
import uuid
from copy import deepcopy
from urllib.parse import urlsplit, parse_qsl, unquote

SERVICES = {
    "telegram": "Telegram", "instagram": "Instagram", "youtube": "YouTube",
    "discord": "Discord", "openai": "ChatGPT", "whatsapp": "WhatsApp",
    "netflix": "Netflix", "twitter": "X / Twitter", "spotify": "Spotify",
    "twitch": "Twitch", "github": "GitHub", "tiktok": "TikTok",
    "reddit": "Reddit", "facebook": "Facebook",
}

# Встроенный v2fly geoip.dat в OneXray содержит только коды стран; групп
# google/facebook/twitter/netflix в нём нет, поэтому geoip-правила не выдаём.
SHARED = {}
DEDICATED = {}
# https://core.telegram.org/resources/cidr.txt — some clients have no geoip:telegram.
SERVICE_CIDRS = {
    "telegram": [
        "91.108.56.0/22", "91.108.4.0/22", "91.108.8.0/22", "91.108.16.0/22",
        "91.108.12.0/22", "149.154.160.0/20", "91.105.192.0/23", "91.108.20.0/22",
        "185.76.151.0/24", "2001:b28:f23d::/48", "2001:b28:f23f::/48",
        "2001:67c:4e8::/48", "2001:b28:f23c::/48", "2a0a:f280::/32",
    ]
}


def normalize_routes(values, *, networks_only=False, service=None):
    """Keep the original API's list format but distinguish IPs from domain suffixes."""
    result = {}
    for value in re.split(r"[\s,;]+", "\n".join(values).strip()):
        if not value:
            continue
        item = value.lower()
        if item.startswith("geoip:"):
            if service in SHARED and item == "geoip:" + SHARED[service]:
                result[item] = None
                continue
            raise ValueError("Для этой группы нет такого набора GeoIP")
        if item.startswith(("https://", "http://")):
            try:
                url = urlsplit(item)
                if url.username is not None or not url.hostname:
                    raise ValueError
                item = url.hostname
            except ValueError:
                raise ValueError("Некорректный адрес сайта") from None
        try:
            if "/" in item:
                # Reject host bits rather than silently expanding an ambiguous prefix.
                item = str(ipaddress.ip_network(item, strict=True))
            elif ":" in item or re.fullmatch(r"[0-9.]+",item):
                if "%" in item:
                    raise ValueError
                item = str(ipaddress.ip_address(item))
            elif networks_only:
                raise ValueError
            else:
                item = item.removeprefix("domain:").removeprefix("*.").rstrip(".")
                item = hostname(item.encode("idna").decode("ascii"))
        except (ValueError, UnicodeError):
            raise ValueError(f"Проверьте адрес «{item[:65]}». Для CIDR укажите начало сети, например 192.0.2.0/24.") from None
        result[item] = None
        if len(result) > 2048:
            raise ValueError("Допустимо до 2048 адресов в списке")
    return list(result)


def route_targets(services, domains, networks):
    sites = ["geosite:" + name for name in services]
    ips = ["geoip:" + DEDICATED[name] for name in services if name in DEDICATED]
    for name in services:
        ips.extend(SERVICE_CIDRS.get(name, []))
        ips.extend(networks.get(name, []))
    for value in domains:
        try:
            ipaddress.ip_network(value)
        except ValueError:
            sites.append("domain:" + value)
        else:
            ips.append(value)
    return list(dict.fromkeys(sites)), list(dict.fromkeys(ips))


def hostname(value):
    try:
        addr = ipaddress.ip_address(value)
    except ValueError:
        if not re.fullmatch(r"(?=.{1,253}$)(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+(?:[a-z]{2,63}|xn--[a-z0-9-]{1,58}[a-z0-9])", value.lower()):
            raise ValueError("Неверное доменное имя")
        return value.lower()
    if not addr.is_global or addr.is_multicast:
        raise ValueError("Служебный адрес")
    return str(addr)

def vless(link):
    url = urlsplit(link.strip())
    opts = dict(parse_qsl(url.query))
    if url.scheme != "vless" or not url.port or not url.hostname:
        raise ValueError("Нужна VLESS-ссылка с портом")
    host = hostname(url.hostname)
    network = opts.get("type","tcp")
    security = opts.get("security")
    flow = opts.get("flow","")
    if network not in ("tcp","raw","ws","grpc") or security not in ("reality","tls"):
        raise ValueError("Поддерживаются TCP, WS и gRPC с TLS или REALITY")
    if flow and (flow != "xtls-rprx-vision" or network not in ("tcp","raw")):
        raise ValueError("Неподдерживаемый flow")
    if opts.get("encryption","none") != "none" or opts.get("allowInsecure","0").lower() not in ("0","false"):
        raise ValueError("Проверьте шифрование и сертификат")
    tls = {"serverName":hostname(opts.get("sni") or host), "fingerprint":opts.get("fp") or "chrome"}
    if security == "reality":
        key = opts.get("pbk","")
        sid = opts.get("sid","")
        if not re.fullmatch(r"[\w-]{43}",key,re.ASCII) or not re.fullmatch(r"(?:[a-fA-F0-9]{2}){0,8}",sid):
            raise ValueError("Неверный ключ или short ID REALITY")
        tls.update(publicKey=key,shortId=sid,spiderX=opts.get("spx",""))
    elif opts.get("alpn"):
        tls["alpn"]=opts["alpn"].split(",")
    stream={"network":network,"security":security,security+"Settings":tls}
    if network=="ws":
        stream["wsSettings"]={"host":hostname(opts.get("host") or tls["serverName"]), "path":opts.get("path") or "/"}
    if network=="grpc":
        stream["grpcSettings"]={"serviceName":opts.get("serviceName",""),"multiMode":opts.get("mode")=="multi"}
    user={"id":str(uuid.UUID(url.username or "")),"encryption":"none","flow":flow}
    # Xray-core 26 удалил VLESS settings.vnext; OneXray использует плоский формат.
    return {"protocol":"vless","settings":{"address":host,"port":url.port,**user},
            "streamSettings":stream}

def feed(text, group):
    text=text.strip()
    if not text.startswith("vless://") and "vless://" not in text:
        text=base64.urlsafe_b64decode("".join(text.split())+"===").decode()
    nodes={"home":[],"lte":[]}
    skipped=0
    current=group
    for line in text.splitlines():
        line = line.strip()
        if not line.startswith("vless://"):
            continue
        name=unquote(line.partition("#")[2]).strip().lower()
        if group=="auto":
            if re.fullmatch(r"wi-?fi\s*[👇⬇️]*",name):
                current="home"
                continue
            if re.fullmatch(r"lte(?:\s*\(мобильный интернет\))?\s*[👇⬇️]*",name):
                current="lte"
                continue
        try:
            node=vless(line)
        except ValueError:
            skipped+=1
            continue
        for target in nodes:
            if current in (target,"both") and node not in nodes[target]:
                nodes[target].append(node)
    if not any(nodes.values()) or (group=="auto" and not all(nodes.values())):
        raise ValueError("Проверьте группу и наличие поддерживаемых VLESS-ссылок")
    return nodes,skipped

def flat(node):
    """Convert legacy VLESS settings.vnext (Xray < 26) to flat Xray 26 settings."""
    if not isinstance(node, dict):
        return node
    settings = node.get("settings")
    if node.get("protocol") != "vless" or not isinstance(settings, dict) or "vnext" not in settings:
        return node
    server = settings["vnext"][0]
    auth = (server.get("users") or [{}])[0]
    return {**node, "settings": {**{k: v for k, v in server.items() if k != "users"}, **auth}}

def eligible(providers, usage, count, user, mode):
    def priority(p):
        return (mode=="lte" and p["limit_gb"]>0,p["priority"],p["id"])
    for p in sorted(providers,key=priority):
        if mode=="lte" and p["limit_gb"]:
            if usage.get((user,p["id"]),0)>=p["limit_gb"]/count:
                continue
            if sum(v for (_,pid),v in usage.items() if pid==p["id"])>=p["limit_gb"]:
                continue
        pool=json.loads(p["nodes"])[mode]
        if pool:
            yield p["id"],pool

def build(exit_node, pools, services, domains, mobile, networks=None, ws_exit=None):
    exit_node = flat(exit_node)
    ws_exit = flat(ws_exit) if ws_exit else ws_exit
    direct={"tag":"direct","protocol":"freedom"}
    out=[direct]
    rules=[]
    balancers=[]
    tags=[]
    # A loopback advances to the next provider only when this tier has no healthy path.
    tiers=[(0,[None]),*pools]
    for index,(pid,nodes) in enumerate(tiers):
        prefix=f"via-{pid}-"
        tags.append(prefix)
        for i,raw_node in enumerate(nodes):
            node = flat(raw_node)
            # LTE WebSocket relays have a separate tested end-to-end TLS path.
            through_ws = node and node["streamSettings"]["network"] == "ws"
            route = deepcopy(ws_exit if through_ws and ws_exit else exit_node)
            route["tag"]=prefix+str(i)
            if node:
                relay="entry-"+route["tag"]
                out.append(dict(node,tag=relay))
                route["streamSettings"]["sockopt"]={"dialerProxy":relay}
            out.append(route)
        fallback="direct"
        if index+1<len(tiers):
            fallback=f"next-{index+1}"
            out.append({"protocol":"loopback","tag":fallback,"settings":{"inboundTag":fallback}})
        balancers.append({"tag":prefix,"selector":[prefix],"strategy":{"type":"leastPing"},"fallbackTag":fallback})
        if index:
            rules.append({"type":"field","inboundTag":[f"next-{index}"],"balancerTag":prefix})
    sites, ips = route_targets(services, domains, networks or {})
    if sites:
        rules.append({"type":"field","domain":sites,"balancerTag":tags[0]})
    if ips:
        rules.append({"type":"field","ip":ips,"balancerTag":tags[0]})
    rules.append({"type":"field","network":"tcp,udp","outboundTag":"direct"})
    return {"remarks":"Мобильный" if mobile else "Домашний",
            "log":{"loglevel":"warning"},
            "inbounds":[{"listen":"127.0.0.1","port":10808,"protocol":"socks","tag":"local",
                         "settings":{"udp":True},"sniffing":{"enabled":True,"destOverride":["http","tls","quic"],"routeOnly":True}}],
            "outbounds":out,"routing":{"domainStrategy":"AsIs","rules":rules,"balancers":balancers},
            "observatory":{"subjectSelector":tags,"probeUrl":"https://www.gstatic.com/generate_204",
                           "probeInterval":"90s","enableConcurrency":True}}
