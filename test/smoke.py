"""Runs the real image against a pretend camera and checks that video arrives."""
import http.cookiejar, json, subprocess, sys, time, urllib.error, urllib.request
from websockets.sync.client import connect

BASE = "http://127.0.0.1:8080"
CAMERA = json.dumps({
    "rtsp": {"username": "cam", "password": "p@ss/w#rd"},
    "app": {"modules": ["api", "rtsp", "exec"]},
    "streams": {"one": "exec:ffmpeg -hide_banner -loglevel error -re -f lavfi -i testsrc=size=640x360:rate=10 "
                       "-f lavfi -i sine -c:v libx264 -preset ultrafast -tune zerolatency -g 10 -pix_fmt yuv420p "
                       "-c:a aac -rtsp_transport tcp -f rtsp {output}"},
})


def sh(*a, check=True):
    return subprocess.run(a, check=check, capture_output=True, text=True).stdout


jar = http.cookiejar.CookieJar()
web = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(jar))


def api(method, path, body=None):
    r = urllib.request.Request(BASE + path, method=method, data=json.dumps(body or {}).encode() if method != "GET" else None)
    try:
        return 200, json.load(web.open(r, timeout=40))
    except urllib.error.HTTPError as e:
        return e.code, json.load(e)


def frames(cam, quality):
    cookie = "; ".join(f"{c.name}={c.value}" for c in jar)
    with connect(f"ws://127.0.0.1:8080/api/live/{cam}/{quality}", additional_headers={"Cookie": cookie}, max_size=None) as ws:
        ws.send(json.dumps({"type": "mse", "value": "avc1.640029,avc1.64002A,avc1.640033,mp4a.40.2"}))
        kind, size, end = None, 0, time.time() + 25
        while time.time() < end and size < 50_000:
            m = ws.recv(timeout=20)
            if isinstance(m, str):
                m = json.loads(m)
                assert m["type"] == "mse", m
                kind = m["value"]
            else:
                size += len(m)
        assert kind and "avc1" in kind and "mp4a" in kind and size >= 50_000, (kind, size)
        return kind, size


try:
    sh("docker", "network", "create", "smoke")
    sh("docker", "run", "-d", "--name", "camera", "--network", "smoke", "alexxit/go2rtc:1.11.0", "go2rtc", "-config", CAMERA)
    sh("docker", "run", "-d", "--name", "mirilla", "--network", "smoke", "-p", "8080:8080", "mirilla")
    for _ in range(30):
        try:
            urllib.request.urlopen(BASE + "/healthz", timeout=2)
            break
        except OSError:
            time.sleep(1)
    print("setup", api("POST", "/api/setup", {"name": "ana", "password": "long enough"}))
    form = {"name": "Pretend", "tz": "Europe/Madrid", "main": "rtsp://camera:8554/one", "sub": "rtsp://camera:8554/one", "user": "cam"}
    code, e = api("POST", "/api/test", {**form, "password": "wrong"})
    assert (code, e["error"]) == (422, "login"), (code, e)
    code, e = api("POST", "/api/test", {**form, "main": "rtsp://camera:9/one", "password": "x"})
    assert (code, e["error"]) == (422, "unreachable"), (code, e)
    code, cam = api("POST", "/api/cameras", {**form, "password": "p@ss/w#rd"})
    assert code == 200 and cam["info"]["width"] == 640 and cam["info"]["audio"] == "aac", (code, cam)
    print("main", frames(cam["id"], "main"))
    print("sub", frames(cam["id"], "sub"))
    sh("docker", "restart", "mirilla")
    time.sleep(4)
    print("after restart", frames(cam["id"], "main"))
    assert "p@ss" not in sh("docker", "logs", "mirilla") and "p%40ss" not in sh("docker", "logs", "mirilla")
    print("all good")
except BaseException:
    for n in ("mirilla", "camera"):
        r = subprocess.run(["docker", "logs", n], capture_output=True, text=True)
        print(f"--- {n}\n{r.stdout[-3000:]}{r.stderr[-3000:]}", file=sys.stderr)
    raise
finally:
    sh("docker", "rm", "-f", "mirilla", "camera", check=False)
    sh("docker", "network", "rm", "smoke", check=False)
