"""Install study-coach and pair with a single HTTPS Studio."""
import getpass, json, os, shutil, sys, tempfile, urllib.request, urllib.error
from pathlib import Path
from urllib.parse import urlsplit

class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self,*args,**kwargs):
        return None

def connect(url,home):
    url=url.rstrip("/")
    u=urlsplit(url)
    if u.scheme!="https" or not u.hostname or u.username is not None or u.query or u.fragment or u.path:
        raise ValueError()
    target=home/"skills"/"study-coach"
    root=Path(__file__).resolve().parent
    (target/"scripts").mkdir(parents=True,exist_ok=True)
    key=os.getenv("DEEPSEEK_API_KEY")
    config=home/"viblearn.json"
    if not key and config.exists():
        key=json.loads(config.read_text(encoding="utf8")).get("DEEPSEEK_API_KEY")
    if not key:
        key=getpass.getpass("Ключ DeepSeek для локальной генерации (Enter, если уже есть в окружении Hermes): ").strip()
    code=getpass.getpass("Одноразовый код Studio: ").strip()
    req=urllib.request.Request(url+"/pair",json.dumps({"code":code}).encode(),
        headers={"X-Home":"1","Content-Type":"application/json"})
    with urllib.request.build_opener(NoRedirect).open(req,timeout=25) as response:
        token=json.load(response)["token"]
    if not isinstance(token,str) or len(token)<32:raise ValueError()
    settings={"STUDY_URL":url,"STUDY_AGENT_TOKEN":token}
    if key and not os.getenv("DEEPSEEK_API_KEY"):settings["DEEPSEEK_API_KEY"]=key
    with tempfile.NamedTemporaryFile(mode="w",dir=home,delete=False) as out:
        json.dump(settings,out)
    os.replace(out.name,config)
    for name in ("SKILL.md","scripts/submit.py"):
        shutil.copyfile(root/"study-coach"/name,target/name)
    shutil.copyfile(root/"study-coach"/"scripts"/"coursekit.py",target/"scripts"/"coursekit.py")
    print("Hermes → viblearn: привязка выполнена. Начните новый диалог в Hermes.")

if __name__=="__main__":
    os.umask(0o077)
    if len(sys.argv)!=2 or not sys.stdin.isatty():sys.exit("python3 hermes/connect.py https://studio.example.org")
    try:connect(sys.argv[1],Path(os.getenv("HERMES_HOME") or Path.home()/".hermes"))
    except urllib.error.HTTPError as ex:sys.exit(f"HTTP {ex.code}. Проверьте адрес и получите новый код.")
    except (OSError,ValueError,KeyError):sys.exit("Проверьте HTTPS-адрес, доступ к Studio и каталог Hermes.")
