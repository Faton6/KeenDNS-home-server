"""Build only permitted transports. Incoming DNS and routing never enter client profiles."""
import base64
import ipaddress
import json
import re
import uuid
from copy import deepcopy
from urllib.parse import urlsplit, parse_qsl, unquote

SERVICES = {"telegram":"Telegram", "instagram":"Instagram", "youtube":"YouTube",
            "discord":"Discord", "openai":"ChatGPT"}

def hostname(value):
    try:
        addr = ipaddress.ip_address(value)
    except ValueError:
        if not re.fullmatch(r"(?=.{1,253}$)(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}", value.lower()):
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
    return {"protocol":"vless","settings":{"vnext":[{"address":host,"port":url.port,"users":[user]}]},
            "streamSettings":stream}

def feed(text, group):
    text=text.strip()
    if not text.startswith("vless://") and "vless://" not in text:
        text=base64.urlsafe_b64decode("".join(text.split())+"===").decode()
    nodes={"home":[],"lte":[]}
    skipped=0
    current=group
    for line in text.splitlines():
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

def build(exit_node, pools, services, domains, mobile):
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
        for i,node in enumerate(nodes):
            route=deepcopy(exit_node)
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
    sites=["geosite:"+s for s in services]+["domain:"+s for s in domains]
    if sites:
        rules.append({"type":"field","domain":sites,"balancerTag":tags[0]})
    if "telegram" in services:
        rules.append({"type":"field","ip":["geoip:telegram"],"balancerTag":tags[0]})
    rules.append({"type":"field","network":"tcp,udp","outboundTag":"direct"})
    return {"remarks":"Мобильный · only Mobile" if mobile else "Домашний",
            "log":{"loglevel":"warning"},
            "inbounds":[{"listen":"127.0.0.1","port":10808,"protocol":"socks","tag":"local",
                         "settings":{"udp":True},"sniffing":{"enabled":True,"destOverride":["http","tls","quic"],"routeOnly":True}}],
            "outbounds":out,"routing":{"domainStrategy":"AsIs","rules":rules,"balancers":balancers},
            "observatory":{"subjectSelector":tags,"probeUrl":"https://www.gstatic.com/generate_204",
                           "probeInterval":"90s","enableConcurrency":True}}
