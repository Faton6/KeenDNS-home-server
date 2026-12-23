"""Upgrade a local Studio env file, preserving unrelated keys and secrets."""
import os, re, sys, tempfile
from pathlib import Path
from urllib.parse import urlsplit

def address(raw, https=True):
    url=raw.strip().rstrip("/")
    parsed=urlsplit(url)
    if (parsed.scheme not in (("https",) if https else ("http","https"))
        or not parsed.hostname or parsed.username is not None or parsed.query or parsed.fragment
        or not re.fullmatch(r"https?://[A-Za-z0-9._:-]+(?:/[A-Za-z0-9_./-]*)?",url)
        or (https and parsed.path)):
        raise ValueError("Invalid address")
    _=parsed.port
    return url

def configure(path, origin, ask=input, manager=False):
    origin=address(origin)
    lines=path.read_text().splitlines()
    def set_value(key,value,old=None):
        for i,line in enumerate(lines):
            if line.startswith(key+"="):
                if old is None or line.split("=",1)[1] in old:
                    lines[i]=key+"="+value
                return
        lines.append(key+"="+value)
    set_value("PUBLIC_URL",origin)
    set_value("PUSH_CONTACT",origin,[""])
    if manager:
        set_value("STUDIO_MANAGER_ALERTS","1")
    set_value("CLOUD_CHECK","http://nextcloud/status.php",["","http://host.docker.internal:8081/status.php"])
    set_value("OFFICE_CHECK","https://collabora:9980/hosting/discovery",[""])
    for key,name,secure in (("IMMICH_LINK","Immich",False),("CLOUD_LINK","Nextcloud",False),
                            ("OFFICE_LINK","Collabora",False),("HERMES_URL","Hermes Gateway без /v1",True)):
        value=ask(f"Адрес {name} (Enter — оставить как есть): ").strip()
        if value:
            url=address(value,secure)
            if secure and url!=next((x.split("=",1)[1] for x in lines if x.startswith(key+"=")),None):
                if any(x.startswith("HERMES_KEY=") and x!="HERMES_KEY=" for x in lines):
                    raise ValueError("Remove previous HERMES_KEY first")
                if ask("Сохранённый в панели ключ Hermes будет отправляться на этот адрес. Подтвердите словом да: ").strip()!="да":
                    raise ValueError("Cancelled")
            set_value(key,url)
    set_value("CLOUD_LINK","http://localhost:8080",["http://localhost:8081"])
    set_value("IMMICH_LINK","http://localhost:5083",["http://localhost:2283"])
    with tempfile.NamedTemporaryFile(mode="w",dir=path.parent,delete=False) as out:
        out.write("\n".join(lines)+"\n")
    os.replace(out.name,path)

if __name__=="__main__":
    try:
        use_manager=sys.argv[1:2]==["--manager"]
        configure(Path("hub/hub.env"),sys.argv[2] if use_manager else sys.argv[1],
                  ask=(lambda _: "") if use_manager else input,manager=use_manager)
    except (ValueError,EOFError,IndexError):
        sys.exit("Проверьте адреса. Для Studio и Gateway нужен HTTPS без пути. Изменения не сохранены.")
