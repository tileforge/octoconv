"""Loopback HTTP and account helpers for the disposable Search deployment."""

from http.client import HTTPConnection
import json
import os
from pathlib import Path
import secrets
import sys
import time

directory = Path(sys.argv[1])
origin = "http://127.0.0.1:" + os.environ["UI_PORT"]


def key(file):
    return {"Authorization": "ApiKey " + (directory / file).read_text().split()[-1]}


owner, other = key("client"), key("other")


def request(path, method="GET", expected=200, data=None, auth=owner, headers=None):
    connection = HTTPConnection("127.0.0.1", int(os.environ["API_PORT"]), timeout=20)
    fields = {**auth, **(headers or {})}
    if isinstance(data, dict):
        data = json.dumps(data).encode()
        fields["Content-Type"] = "application/json"
    try:
        connection.request(method, "/v1/" + path, data, fields)
        response = connection.getresponse()
        body = response.read()
        if response.status != expected:
            raise AssertionError(f"{method} {path} returned {response.status}, expected {expected}")
        return body, response.headers
    finally:
        connection.close()


def api(*args, **kwargs):
    return json.loads(request(*args, **kwargs)[0])


def upload(name, data, auth=owner):
    headers = {"Content-Type": "application/octet-stream", "X-Octoconv-Filename": name}
    return api("library/upload", "POST", 201, data, auth, headers)


def ready(source, mode="duplicates", auth=owner):
    for _ in range(150):
        result = api(f"library/{source}/similar?mode={mode}", auth=auth)
        if result["status"] == "ready" and result["indexed"] == result["total"]:
            return result["matches"]
        time.sleep(1)
    raise AssertionError(f"{mode} {result['status']} {result['indexed']}/{result['total']}")


def visibility(source):
    viewer = dict(login="reader", password=secrets.token_hex(24))
    (directory / "viewer").write_text(json.dumps(viewer))
    request("system/users", "POST", 204, dict(viewer, client_id=os.environ["OPERATOR_CLIENT_IDS"], role="viewer"))
    fields = {"Origin": origin, "X-Octoconv-Workspace": "v1"}
    body, response = request("auth/login", "POST", 200, viewer, fields)
    fields["Authorization"] = "Session " + json.loads(body)["session_id"]
    fields["Cookie"] = response["Set-Cookie"].split(";")[0]
    request(f"library/{source}/similar", auth=fields, expected=404)
    request("library/search/reindex", "POST", 404, auth=fields)
    job = api(f"library/{source}/jobs", "POST", 202, dict(operation="archive", target="zip"))["job_id"]
    for _ in range(60):
        status = api("jobs/" + job)["status"]
        if status == "done":
            break
        assert status in ("active", "queued"), status
        time.sleep(1)
    saved = api("library/files", "POST", 201, dict(job_id=job, side="result", ordinal=0, folder_id=""))["id"]
    same = upload("hidden.zip", request(f"library/{saved}/content")[0])
    assert [m["file"]["id"] for m in ready(saved)] == [same["id"]]
    visible = api(f"library/{saved}/similar?limit=1", auth=fields)
    assert visible == dict(status="ready", total=1, indexed=1, matches=[])
    request("auth/logout", "POST", 204, auth=fields)
