from test_hub_copy import isolated_studio


def test_attempt(isolated_studio):
    c, s = isolated_studio
    cid = s.study.demo()["id"]
    path = f"/studio/courses/{cid}/lessons/0/"
    for index in range(4):
        q = c.get(path + "quiz").json()
        assert q["index"] == index and "correct" not in q
        body = dict(turn=q["turn"], index=index, answer=0)
        res = c.post(path + "answer", json=body)
        assert res.status_code == 200 and "why" in res.json()
        assert c.post(path + "answer", json=body).status_code == 409
    assert res.json()["score"] is not None
    assert c.get(path + "quiz").json()["turn"] == 1


def test_slot(isolated_studio):
    c, s = isolated_studio
    state = s.state()
    body = dict(kind="media", day="0", hour=22, oldDay=state["media"][0], oldHour=state["media"][1])
    assert c.post("/studio/slot", json=body).status_code == 200
    assert c.post("/studio/slot", json=body).status_code == 409
    assert s.state()["media"] == [0, 22] and s.state()["links"] == state["links"]
    assert c.post("/studio/slot", json=dict(body, hour=24)).status_code == 422
