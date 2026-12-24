from sources import *
import hmac, connections
from urllib.parse import urlparse
import mimetypes

def publication_bot():
    return env("TG_PUBLISH_BOT") or env("TG_BOT")

def telegram(method,**body):
    token=publication_bot() if method=="sendMessage" else env("TG_BOT")
    res=json_call("POST","https://api.telegram.org/bot"+token+"/"+method,json=body)
    if not res["ok"]:raise ValueError("telegram")
    return res["result"]

def notify(text):
    bot,owner=connections.alerts()
    if bot and owner:
        try:
            json_call("POST","https://api.telegram.org/bot"+bot+"/sendMessage",
                      json={"chat_id":owner,"text":text+"\n"+env("PUBLIC_URL","")})
        except Exception:print("Telegram notification failed",flush=True)

def ticket(name,expiry):
    return hmac.new(env("HUB_PASSWORD").encode(),f"{name}/{expiry}".encode(),"sha256").hexdigest()

def media_url(name):
    expiry=int(time.time())+3600
    return env("PUBLIC_URL").rstrip("/")+f"/delivery/{expiry}/{ticket(name,expiry)}/{name}"

def configured():
    return {"tg":bool(publication_bot() and env("TG_CHANNEL")),
            "x":bool(env("X_TOKEN")),"li":bool(env("LI_TOKEN") and env("LI_PERSON")),
            "ig":bool(env("IG_TOKEN") and env("IG_ACCOUNT") and env("PUBLIC_URL","").startswith("https://"))}

def instagram(data):
    base="https://graph.instagram.com/"+env("IG_VERSION","v24.0")+"/"
    account=env("IG_ACCOUNT")+"/"
    headers=bearer(env("IG_TOKEN"))
    def create(**payload):
        cid=json_call("POST",base+account+"media",headers=headers,data=payload)["id"]
        for _ in range(90):
            time.sleep(4)
            status=json_call("GET",base+cid,headers=headers,params={"fields":"status_code"})["status_code"]
            if status=="FINISHED":return cid
            if status in ("ERROR","EXPIRED"):raise ValueError("container")
        raise TimeoutError()
    fs=data["files"]
    if len(fs)>1:
        ids=[create(image_url=media_url(f),is_carousel_item="true") for f in fs]
        cid=create(media_type="CAROUSEL",children=",".join(ids),caption=data["ig"])
    elif fs[0].endswith(".mp4"):
        cid=create(media_type="REELS",video_url=media_url(fs[0]),caption=data["ig"])
    else:cid=create(image_url=media_url(fs[0]),caption=data["ig"])
    return json_call("POST",base+account+"media_publish",headers=headers,data={"creation_id":cid})["id"]

def publish(net,data):
    if net=="ig":return instagram(data)
    if net=="tg":
        return telegram("sendMessage",chat_id=env("TG_CHANNEL"),text=data["tg"],
            link_preview_options={"is_disabled":True})["message_id"]
    if net=="x":
        return json_call("POST","https://api.x.com/2/tweets",headers=bearer(env("X_TOKEN")),
            json={"text":data["x"]})["data"]["id"]
    if net!="li":raise ValueError("target")
    r=requests.post("https://api.linkedin.com/v2/ugcPosts",
        headers={**bearer(env("LI_TOKEN")),"X-Restli-Protocol-Version":"2.0.0"},
        json={"author":env("LI_PERSON"),"lifecycleState":"PUBLISHED","specificContent":{
        "com.linkedin.ugc.ShareContent":{"shareCommentary":{"text":data["li"]},"shareMediaCategory":"NONE"}},
        "visibility":{"com.linkedin.ugc.MemberNetworkVisibility":"PUBLIC"}},timeout=45,allow_redirects=False)
    r.raise_for_status()
    return r.headers.get("x-restli-id") or r.json()["id"]
