"""API assertions for each stage of the Standalone Search smoke test."""

import json
import math
import sys

from api import api, directory, key, other, ready, request, upload, visibility

stage = sys.argv[2]
state = directory / "files.json"
files = json.loads(state.read_text()) if state.exists() else {}
capability = "X-Octoconv-Library-Search"
payload = b"Standalone file example\n"
if stage == "default":
    assert capability not in request("formats")[1]
    files["source"] = upload("note.txt", payload)["id"]
    request(f"library/{files['source']}/similar", expected=503)
    print("Default Core accepts uploads with Search disabled")

elif stage == "hashes":
    assert request("formats")[1][capability] == "v1"
    source = files["source"]
    duplicate = upload("renamed.txt", payload)
    foreign = upload("foreign.txt", payload, other)
    request(f"library/{source}/similar", auth=other, expected=404)
    request(f"library/{foreign['id']}/similar", expected=404)
    assert ready(foreign["id"], auth=other) == []
    assert [m["file"]["id"] for m in ready(source)] == [duplicate["id"]]
    path = "library/" + duplicate["id"]
    changed = api(path, "PUT", 200, dict(name="changed.txt", version=duplicate["version"],
                                        folder_id="", favorite=True))
    assert changed["version"] != duplicate["version"]
    assert [m["file"]["version"] for m in ready(source)] == [changed["version"]]
    request(path + "?version=" + changed["version"], "DELETE", 204)
    assert ready(source) == []
    visibility(source)
    print("Hash-only copies, version change, deletion, tenant isolation and viewer access verified")

elif stage == "geometry":
    for name in ("drilled", "rotated", "scaled", "box", "renamed"):
        data = (directory / ("drilled.step" if name == "renamed" else name + ".step")).read_bytes()
        files[name] = upload(name + (".stp" if name in ("rotated", "renamed") else ".step"), data)["id"]
    source = files["drilled"]
    assert [m["file"]["id"] for m in ready(source)] == [files["renamed"]]
    for mode in ("size", "shape"):
        matches = ready(source, mode)
        assert len(matches) == 4
        first = matches[0]
        assert first["match"] == "duplicate" and first["score"] == 1 and first["file"]["id"] == files["renamed"]
        assert all(m["match"] == "similar" for m in matches[1:])
        assert all(a["score"] >= b["score"] for a, b in zip(matches, matches[1:]))
        parts = {m["file"]["id"]: m for m in matches[1:]}
        rotated, scaled, plain = (parts[files[k]] for k in ("rotated", "scaled", "box"))
        assert rotated["score"] > .999 and math.isclose(rotated["scale"], 1, abs_tol=.001)
        assert math.isclose(scaled["scale"], 2, abs_tol=.001)
        assert scaled["holes_delta"] == rotated["holes_delta"] == 0 and plain["holes_delta"] == -1
        assert (scaled["score"] > .999 if mode == "shape" else scaled["score"] < .9)
        assert plain["score"] < scaled["score"]
        print(mode, [(m["file"]["name"], round(m["score"], 4), m.get("holes_delta")) for m in matches])
    assert api("library/search/reindex", "POST", 202) == dict(status="indexing")
    assert len(ready(source, "shape")) == 4
    print("Explicit rebuild restored geometry results")

elif stage == "outage":
    request(f"library/{files['source']}/similar", expected=503)
    files["offline"] = upload("offline.txt", payload)["id"]
    assert request(f"library/{files['offline']}/content")[0] == payload
    print("Search unavailable, upload and download verified")

elif stage == "recovery":
    assert [m["file"]["id"] for m in ready(files["source"])] == [files["offline"]]
    assert len(ready(files["drilled"], "size")) == 4
    print("Automatic indexing recovered after Search restart")

elif stage == "logs":
    logs = (directory / "logs").read_bytes()
    for name in ("token", "password"):
        path = directory / name
        assert len(path.read_bytes()) == 64 and path.read_bytes() not in logs
        path.unlink()
    for name in ("client", "other"):
        assert key(name)["Authorization"].split()[-1].encode() not in logs
    assert json.loads((directory / "viewer").read_text())["password"].encode() not in logs
    print("No Search secrets, test keys or viewer password in Compose logs")
else:
    raise ValueError("Unknown test stage")
state.write_text(json.dumps(files))
