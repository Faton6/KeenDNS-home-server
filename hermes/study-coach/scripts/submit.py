"""Build locally with DeepSeek, then deliver only the validated course."""
import sys, os, json, hashlib, base64, urllib.request, urllib.error
from pathlib import Path
from urllib.parse import urlparse
if not Path(__file__).with_name("coursekit.py").exists():
    sys.path.append(str(Path(__file__).resolve().parents[3]/"hub"))
from coursekit import bundle,outline,lesson,repository,text

class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self,*args,**kwargs):
        return None

def request(url,token,method="GET",body=None):
    raw=json.dumps(body,ensure_ascii=False).encode() if body is not None else None
    req=urllib.request.Request(url,raw,method=method,headers={"Content-Type":"application/json",
        "Authorization":"Bearer "+token,"X-Home":"1","Accept":"application/vnd.github+json"})
    with urllib.request.build_opener(NoRedirect).open(req,timeout=45) as res:return json.load(res)

def build(input_path,output_path):
    brief=json.loads(input_path.read_text(encoding="utf-8-sig"))
    if not os.getenv("DEEPSEEK_API_KEY"):raise ValueError("DEEPSEEK_API_KEY")
    course=dict(title=text(brief["title"],160),brief=text(brief["brief"],16000),total=int(brief["count"]))
    if not 2<=course["total"]<=16:raise ValueError("count")
    cache=output_path.with_suffix(".partial")
    fingerprint=hashlib.sha256(input_path.read_bytes()).hexdigest()
    if cache.exists():
        state=json.loads(cache.read_text(encoding="utf8"))
        if state["source"]!=fingerprint:raise ValueError("Use a new output file for a changed brief")
    else:
        state=dict(source=fingerprint,plan=outline(course),units=[])
        cache.write_text(json.dumps(state,ensure_ascii=False),encoding="utf8")
    plan=state["plan"]
    for i in range(len(state["units"]),len(plan)):
        state["units"].append(dict(**plan[i],**lesson(course,plan,i)))
        tmp=cache.with_suffix(".writing")
        tmp.write_text(json.dumps(state,ensure_ascii=False),encoding="utf8")
        tmp.replace(cache)
        print(i+1,"/",len(plan),flush=True)
    data=bundle(dict(version=1,title=course["title"],slug=brief["slug"],lessons=state["units"]))
    output_path.write_text(json.dumps(data,ensure_ascii=False),encoding="utf8")
    cache.unlink()
    print("Validated",output_path)

def deliver(path):
    data=bundle(json.loads(path.read_text(encoding="utf-8-sig")))
    url=os.getenv("STUDY_URL","").rstrip("/")
    repo=os.getenv("COURSE_REPO")
    if repo:
        base=repository(repo)
        token=os.environ["COURSE_WRITE_TOKEN"]
        if request(base,token)["private"] is not True:raise ValueError("Private repository required")
        dest=base+"/contents/courses/"+data["slug"]+".json"
        raw=json.dumps(data,ensure_ascii=False).encode()
        payload=dict(message="Publish study course: "+data["slug"],content=base64.b64encode(raw).decode())
        try:
            prev=request(dest,token)
            if base64.b64decode(prev["content"])==raw:
                print("Already published",url+"/#study")
                return
            payload["sha"]=prev["sha"]
        except urllib.error.HTTPError as ex:
            if ex.code!=404:raise
        result=request(dest,token,"PUT",payload)
        print("Committed",result["commit"]["sha"],url+"/#study")
    else:
        u=urlparse(url)
        token=os.environ["STUDY_AGENT_TOKEN"]
        if not u.hostname or u.username or u.password or u.path or u.query or u.fragment or len(token)<32:raise ValueError("STUDY_URL / STUDY_AGENT_TOKEN")
        if u.scheme!="https" and not (u.scheme=="http" and u.hostname in ("localhost","127.0.0.1","::1")):raise ValueError("Use HTTPS or loopback")
        result=request(url+"/agent/study",token,"POST",data)
        print("Imported",int(result["id"]),url+"/#study")

if __name__=="__main__":
    os.umask(0o077)
    config=Path(__file__).resolve().parents[3]/"viblearn.json"
    if config.exists() and Path(__file__).resolve().parents[2].name=="skills":
        local=json.loads(config.read_text(encoding="utf8"))
        if local.get("DEEPSEEK_API_KEY") and not os.getenv("DEEPSEEK_API_KEY"):
            os.environ["DEEPSEEK_API_KEY"]=local["DEEPSEEK_API_KEY"]
        os.environ.pop("COURSE_REPO",None)
        for k in ("STUDY_URL","STUDY_AGENT_TOKEN"):os.environ[k]=local[k]
    if len(sys.argv)==4 and sys.argv[1]=="build":build(Path(sys.argv[2]),Path(sys.argv[3]))
    elif len(sys.argv)==3 and sys.argv[1]=="deliver":deliver(Path(sys.argv[2]))
    else:sys.exit("build BRIEF.json COURSE.json | deliver COURSE.json")
