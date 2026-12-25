"""Runs the real image against a pretend camera and checks that video arrives."""
import hashlib, http.cookiejar, json, os, re, socket, subprocess, sys, threading, time, urllib.error, urllib.request
from playwright.sync_api import sync_playwright
from websockets.sync.client import connect

BASE = "http://127.0.0.1:8080"
CAMERA = json.dumps({
    "rtsp": {"username": "cam", "password": "p@ss/w#rd"},
    "app": {"modules": ["api", "rtsp", "exec"]},
    "streams": {"two": "exec:ffmpeg -hide_banner -loglevel error -re -f lavfi -i testsrc2=size=1280x720:rate=10 "
                       "-f lavfi -i sine -c:v libx264 -preset ultrafast -tune zerolatency -g 10 -pix_fmt yuv420p "
                       "-c:a aac -rtsp_transport tcp -f rtsp {output}",
                "one": "exec:ffmpeg -hide_banner -loglevel error -re -f lavfi -i testsrc=size=640x480:rate=10 "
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


def home(page, shot):
    """What Home Assistant does, with a key made on the settings page."""
    page.click("[data-a=addKey]")
    page.click("#key .pri")
    key = page.wait_for_selector("#newKey").input_value()
    assert key.startswith("mirilla_"), key
    page.wait_for_selector(".t-users :text('Home Assistant')")
    shot("key")
    page.click("#dlg [data-a=close]")
    shot("keys")

    def ask(path, body=None):
        r = urllib.request.Request(BASE + path, method="PUT" if body else "GET", data=json.dumps(body).encode() if body else None)
        r.add_header("Authorization", "Bearer " + key)
        return urllib.request.urlopen(r, timeout=20)

    cameras = json.load(ask("/api/home"))["cameras"]
    for c in cameras:
        began = time.time()
        with ask(f"/api/home/{c['id']}/picture") as p:
            picture = p.read()
        print(f"seconds for a picture of {c['name']} (records: {c['record']}): {time.time() - began:.1f}, {len(picture)} bytes")
        assert picture[:2] == b"\xff\xd8" and len(picture) > 5000
    c = next(c for c in cameras if c["online"])
    began = time.time()
    with urllib.request.urlopen(BASE + c["video"], timeout=20) as v:
        start = v.read(188 * 500)
    print(f"seconds until live video: {time.time() - began:.1f}")
    assert start[0] == 0x47 and start[188] == 0x47
    found = subprocess.run(["docker", "exec", "-i", "mirilla", "ffprobe", "-v", "error", "-show_entries", "stream=codec_name", "-of", "csv=p=0", "-i", "pipe:0"], input=start, capture_output=True).stdout.decode()
    assert "h264" in found and "aac" in found, found
    with ask("/api/home/events") as e:
        def news():
            while True:
                line = e.readline().decode()
                if line.startswith("data: "):
                    return json.loads(line[6:])
        before = news()["cameras"][0]["record"]
        for want in (not before, before):
            ask(f"/api/home/{cameras[0]['id']}/recording", {"record": want}).close()
            while news()["cameras"][0]["record"] != want:
                pass
    page.click("[data-a=removeKey]")
    page.click("[data-a=removeKeyNow]")
    page.wait_for_selector("#dlg", state="hidden")
    try:
        ask("/api/home")
        raise AssertionError("the removed key still works")
    except urllib.error.HTTPError as x:
        assert x.code == 401


class Doorbell:
    """Pretends to be a Tapo doorbell: checks the login and keeps the sound."""

    def __init__(self):
        self.address = sh("docker", "network", "inspect", "smoke", "-f", "{{(index .IPAM.Config 0).Gateway}}").strip()
        self.sound, self.open = b"", 0
        server = socket.create_server(("0.0.0.0", 8800))
        threading.Thread(target=lambda: [threading.Thread(target=self.serve, args=(server.accept()[0],), daemon=True).start() for _ in iter(int, 1)], daemon=True).start()

    def serve(self, c):
        f = c.makefile("rb")

        def heads():
            h = {}
            while (line := f.readline().decode().strip()):
                k, _, v = line.partition(":")
                h[k.lower()] = v.strip()
            return h
        md5 = lambda *p: hashlib.md5(":".join(p).encode()).hexdigest()
        f.readline(), heads()
        c.sendall(b'HTTP/1.0 401 Unauthorized\r\nWWW-Authenticate: Digest realm="R",encrypt_type="3",qop="auth",nonce="N"\r\n\r\n')
        f.readline()
        a = dict(re.findall(r'(\w+)="([^"]*)"', heads().get("authorization", "")))
        secret = hashlib.sha256(b"tapo password").hexdigest().upper()
        if a.get("response") != md5(md5("admin", "R", secret), "N", "00000001", a.get("cnonce", ""), "auth", md5("POST", "/stream")):
            return c.sendall(b"HTTP/1.0 401 Unauthorized\r\n\r\n"), c.close()
        c.sendall(b"HTTP/1.0 200 OK\r\n\r\n")
        self.open += 1
        while (line := f.readline()):
            if not line.startswith(b"--"):
                continue
            h = heads()
            b = f.read(int(h["content-length"]))
            if "json" in h["content-type"]:
                r = b'{"params":{"error_code":0,"session_id":"7"}}'
                c.sendall(b"----device-stream-boundary--\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s\r\n" % (len(r), r))
                continue
            for p in (b[i:i + 188] for i in range(0, len(b), 188)):
                if (p[1] & 31) << 8 | p[2] == 0x100:
                    data = p[5 + p[4]:] if p[3] & 32 else p[4:]
                    self.sound += data[14:] if p[1] & 64 else data
        self.open -= 1


def browser():
    """Uses the real page in Chrome: log in, add a camera, watch, lose the camera, get it back."""
    os.makedirs("shots", exist_ok=True)
    playing = "() => { const v = [...document.querySelectorAll('.pic')]; return v.length && v.every(x => x.dataset.state === 'playing' && x.querySelector('video').videoWidth) }"
    with sync_playwright() as p:
        chrome = p.chromium.launch(channel="chrome", args=["--use-fake-device-for-media-stream", "--use-fake-ui-for-media-stream"])
        page = chrome.new_page(viewport={"width": 1280, "height": 800}, locale="en-GB")
        problems = []
        page.on("pageerror", lambda e: problems.append(str(e)))
        page.on("console", lambda m: problems.append(m.text) if "Content Security" in m.text else None)
        shot = lambda name: page.screenshot(path=f"shots/{name}.png")
        page.goto(BASE)
        page.wait_for_selector("#gate")
        shot("login")
        page.fill("[name=name]", "ana")
        page.fill("[name=password]", "long enough")
        page.click("#gate .pri")
        page.wait_for_function(playing, timeout=30_000)

        page.click("nav [data-v=settings]")
        page.click(".fab")
        for k, v in {"name": "Garden", "main": "rtsp://camera:8554/two", "user": "cam", "password": "p@ss/w#rd"}.items():
            page.fill(f"#camera [name={k}]", v)
        page.select_option("#camera [name=placeId]", "new")
        page.fill("#camera [name=newPlace]", "Outside")
        page.select_option("#camera [name=tz]", "Europe/Sofia")
        page.click("[data-a=test]")
        page.wait_for_function("() => document.querySelector('.ok').textContent.includes('1280')", timeout=30_000)
        shot("add-camera")
        page.click("#camera .pri")
        page.wait_for_function("() => document.querySelectorAll('#order .cam').length === 2", timeout=30_000)
        shot("settings")
        names = lambda: page.locator("#order b").all_inner_texts()
        assert names() == ["Pretend", "Garden"], names()

        # A place's time zone reaches the clock of its cameras.
        page.click(".t-places .open")
        page.select_option("#place [name=tz]", "Asia/Tokyo")
        shot("place")
        page.click("#place .pri")
        page.wait_for_function("() => document.querySelector('.t-places .open')?.textContent.includes('Tokyo') && document.querySelector('#dlg').hidden")
        page.click(".cam .open >> nth=1")
        assert "Asia/Tokyo" in page.inner_text("#placeTime") and page.is_hidden("#zone")
        shot("edit-camera")
        page.click("[data-a=close]")

        # Drag the second camera above the first, reload, then move it back with the keyboard.
        grip, top = page.locator(".grip").nth(1).bounding_box(), page.locator(".grip").nth(0).bounding_box()
        page.mouse.move(grip["x"] + 20, grip["y"] + 30)
        page.mouse.down()
        page.mouse.move(top["x"] + 20, top["y"] + 40, steps=5)
        page.mouse.move(top["x"] + 20, top["y"] + 10, steps=5)
        shot("dragging")
        with page.expect_response("**/api/order") as r:
            page.mouse.up()
        assert r.value.ok and names() == ["Garden", "Pretend"], names()
        page.reload()
        page.wait_for_selector(".grip")
        assert names() == ["Garden", "Pretend"], names()
        with page.expect_response("**/api/order") as r:
            page.locator(".grip").nth(0).press("ArrowDown")
        assert r.value.ok and names() == ["Pretend", "Garden"], names()
        page.click("nav [data-v=live]")
        page.wait_for_function(playing, timeout=30_000)
        shot("grid")
        clocks = [int(x[11:13]) for x in page.locator(".grid .ck").all_inner_texts()]
        assert (clocks[1] - clocks[0]) % 24 in (7, 8), clocks  # Tokyo and Madrid

        # A doorbell, told apart by its address.
        page.click("nav [data-v=settings]")
        page.click("#order .open >> nth=1")
        page.fill("#camera [name=doorbell]", "front door")
        page.click("#camera .pri")
        page.wait_for_function("() => document.querySelector('#camera .err').textContent.includes('192.168')")
        door = Doorbell()
        page.fill("#camera [name=doorbell]", door.address)
        page.fill("#camera [name=talkPassword]", "wrong")
        page.click("#camera .pri")
        page.wait_for_function("() => document.querySelector('#camera .err').textContent.includes('Tapo account')")
        page.fill("#camera [name=talkPassword]", "tapo password")
        page.locator("#talkPassword").scroll_into_view_if_needed()
        shot("doorbell-form")
        page.click("#camera .pri")
        page.wait_for_selector("#dlg", state="hidden")
        page.click("nav [data-v=live]")
        page.wait_for_function(playing, timeout=30_000)
        with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as bell:
            bell.sendto(b"mirilla ring 192.0.2.8", ("127.0.0.1", 20005))
            time.sleep(1)
            assert not page.locator("#ring").count(), "somebody else's doorbell"
            bell.sendto(b"mirilla ring " + door.address.encode(), ("127.0.0.1", 20005))
        page.wait_for_selector("#ring")
        assert "Garden" in page.inner_text("#ring"), page.inner_text("#ring")
        time.sleep(1)
        shot("ring")
        page.set_viewport_size({"width": 390, "height": 800})
        shot("phone-ring")
        page.set_viewport_size({"width": 1280, "height": 800})
        page.click("#ring [data-a=answer]")
        page.wait_for_selector("#big")
        assert "Garden" in page.inner_text(".head") and not page.locator("#ring").count()
        page.click(".head [data-a=go]")
        page.wait_for_function(playing, timeout=30_000)
        # Again, and this time somebody answers. The pretend microphone beeps.
        time.sleep(4)  # sooner it would be the same press
        with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as bell:
            bell.sendto(b"mirilla ring " + door.address.encode(), ("127.0.0.1", 20005))
        page.click("#ring [data-a=answerTalk]", timeout=10_000)
        page.wait_for_selector("#talk[data-state=on]", timeout=15_000)
        assert not page.evaluate("() => document.querySelector('#big video').muted"), "can't hear the visitor"
        time.sleep(4)
        shot("talking")
        loud = sum(b not in (0x55, 0xD5, 0x54, 0xD4) for b in door.sound)
        assert door.open == 1 and 28_000 < len(door.sound) < 60_000 and loud > 500, (door.open, len(door.sound), loud)
        page.set_viewport_size({"width": 390, "height": 800})
        shot("phone-talking")
        page.click("#talk")
        page.wait_for_selector("#talk[data-state=off]")
        page.set_viewport_size({"width": 1280, "height": 800})
        page.click("#talk")
        page.wait_for_selector("#talk[data-state=on]", timeout=15_000)
        page.click("[data-a=sound]")
        page.click(".head [data-a=go]")  # leaving hangs up
        for _ in range(50):
            if not door.open:
                break
            time.sleep(0.1)
        assert not door.open, "still talking"
        print("setup talking works, bytes heard:", len(door.sound), "loud:", loud)
        page.wait_for_function(playing, timeout=30_000)
        print("the doorbell rang")

        # "Pretend" is 4:3 and "Garden" 16:9. Changing one must not touch the other.
        look = """s => [...document.querySelectorAll(s)].map(p => { const r = p.getBoundingClientRect();
            return [Math.round(r.width / r.height * 100) / 100, getComputedStyle(p.querySelector('video')).objectFit] })"""
        for shape, fit, grid, alone in [("16:9", "crop", [1.78, "cover"], [1.78, "cover"]),
                                        ("16:9", "stretch", [1.78, "fill"], [1.78, "fill"]),
                                        ("16:9", "whole", [1.78, "contain"], [1.33, "contain"]),
                                        ("4:3", None, [1.33, None], [1.33, None]),
                                        ("", None, [1.33, "cover"], [1.33, "cover"])]:
            page.click("nav [data-v=settings]")
            page.click("#order .open >> nth=0")
            page.select_option("#camera [name=shape]", shape)
            assert page.is_visible("#fit") == bool(fit), (shape, fit)
            if fit:
                page.select_option("#camera [name=fit]", fit)
            if fit == "stretch":
                page.locator("#fit").scroll_into_view_if_needed()
                shot("shape-form")
            page.click("#camera .pri")
            page.wait_for_selector("#dlg", state="hidden")
            page.click("nav [data-v=live]")
            page.wait_for_selector(".grid")
            page.wait_for_function(playing, timeout=30_000)
            got = page.evaluate(look, ".grid .pic")
            assert got[0][0] == grid[0] and grid[1] in (None, got[0][1]) and got[1] == [1.78, "cover"], (shape, fit, got)
            shot(f"shape-{fit or shape.replace(':', '-') or 'original'}")
            page.click(".grid .pic >> nth=0")
            page.wait_for_selector("#big")
            page.wait_for_function(playing, timeout=30_000)
            got = page.evaluate(look, "#big")[0]
            assert got[0] == alone[0] and alone[1] in (None, got[1]), (shape, fit, got)
            page.click(".head [data-a=go]")
            page.wait_for_selector(".grid")
        page.wait_for_function(playing, timeout=30_000)

        page.click(".grid .pic >> nth=1")
        page.wait_for_selector("#big")
        page.wait_for_function(playing, timeout=30_000)
        page.click("[data-a=sound]")
        time.sleep(3)
        late = page.evaluate("() => { const v = document.querySelector('video'); return v.buffered.end(v.buffered.length - 1) - v.currentTime }")
        # Full screen can be left without a keyboard.
        assert page.is_hidden("#big .leave")
        page.click(".tool [data-a=full]")
        page.wait_for_function("() => document.fullscreenElement?.id === 'big'")
        page.wait_for_selector("#big .leave")
        shot("full-screen")
        page.wait_for_selector("#big.rest", timeout=8_000)
        page.mouse.move(500, 300)
        page.wait_for_selector("#big:not(.rest)")
        page.click("#big .leave")
        page.wait_for_function("() => !document.fullscreenElement")
        assert late < 3 and not page.evaluate("() => document.querySelector('video').muted"), late
        print("seconds behind live:", round(late, 2))
        shot("camera")

        # Leaving the live view for a moment keeps the pictures connected.
        page.click(".head [data-a=go]")
        page.wait_for_selector(".grid")
        page.wait_for_function(playing, timeout=30_000)
        sockets = []
        page.on("websocket", sockets.append)
        page.click("nav [data-v=settings]")
        page.wait_for_selector("#order")
        time.sleep(4)
        moving = "async () => { const v = [...document.querySelectorAll('.grid video')], a = v.map((x) => x.currentTime); await new Promise((r) => setTimeout(r, 1500)); return v.length === 2 && v.every((x, i) => x.currentTime > a[i] && x.buffered.end(x.buffered.length - 1) - x.currentTime < 3) }"
        page.click("nav [data-v=live]")
        page.wait_for_selector(".grid")
        assert page.evaluate(playing), "not back at once"
        assert page.evaluate(moving), "back but standing still"
        assert not sockets, len(sockets)
        # Without a low-resolution stream, the camera's page goes on with the same video.
        page.click(".grid .pic >> nth=1")
        page.wait_for_selector("#big")
        assert page.evaluate(playing) and not sockets, len(sockets)
        page.click(".head [data-a=go]")
        page.wait_for_selector(".grid")
        # Otherwise full quality starts with the last picture.
        still = "async (go) => { document.querySelector(go).click(); while (!document.querySelector('#big')) await new Promise((r) => setTimeout(r)); const s = document.querySelector('#big .still'); return !s.hidden && s.width > 100 }"
        assert page.evaluate(still, ".grid .pic:nth-child(1)"), "no picture while waiting"
        page.wait_for_function(playing, timeout=30_000)
        assert page.is_hidden("#big .still") and len(sockets) == 1, len(sockets)
        page.click(".head [data-a=go]")
        page.wait_for_selector(".grid")
        page.wait_for_function(playing, timeout=30_000)
        # Checked further down, once the connections had time to end.
        idle, fresh = chrome.new_context(storage_state=page.context.storage_state(), locale="en-GB").new_page(), []
        idle.on("pageerror", lambda e: problems.append(str(e)))
        idle.on("websocket", fresh.append)
        idle.goto(BASE + "/#live")
        idle.wait_for_function(playing, timeout=30_000)
        idle.click("nav [data-v=settings]")
        left = time.time()
        assert len(fresh) == 2, len(fresh)
        print("pictures kept while away")

        # Recording: only the second camera, which is never still.
        page.click("nav [data-v=recordings]")
        page.wait_for_selector("#clips [data-a=go]")
        shot("recordings-empty")
        page.click("#clips [data-a=go]")
        # The first camera records all the time from here on; looked at in the end.
        with page.expect_response("**/api/recording"):
            page.select_option("[data-set=minutes]", "1")
        assert page.is_disabled("[data-set=size]"), "there is no graphics chip here"
        page.click(".rcam >> nth=0 >> [data-v$='/always']")
        page.wait_for_selector(".rcam >> nth=0 >> [data-v$='/always'][aria-pressed=true]")
        page.click(".rcam >> nth=1 >> [data-v$='/moving']")
        page.wait_for_selector(".rcam >> nth=1 >> [data-v$='/moving'][aria-pressed=true]")
        page.locator(".rcam >> nth=1 >> input[type=range]").fill("9")
        page.wait_for_function("() => document.querySelectorAll('.rcam[data-state=recording]').length === 2", timeout=30_000)
        time.sleep(4)
        shot("recording-settings")
        # Ignored areas: covering the whole picture silences the camera, uncovering it brings it back.
        garden = page.locator(".rcam").nth(1).get_attribute("data-id")
        level = "async ([id, more]) => { const s = (await (await fetch('/api/recording')).json()).cameras[id]; return more ? s.level >= 1 : s.level < 0.05 }"
        page.click(f"[data-a=mask][data-v={garden}]")
        page.wait_for_selector("#mask[data-state=playing]", timeout=30_000)
        colour = "() => { const d = document.querySelector('#paint').getContext('2d').getImageData(0, 0, 960, 540).data; let n = 0; for (let i = 0; i < d.length; i += 4) n += d[i] > 200 && d[i + 2] < 60 && d[i + 3] > 100; return n > 500 }"
        page.wait_for_function(colour, timeout=10_000)
        b = page.locator("#paint").bounding_box()
        stroke = lambda y, x0, x1: (page.mouse.move(b["x"] + b["width"] * x0, b["y"] + b["height"] * y), page.mouse.down(), page.mouse.move(b["x"] + b["width"] * x1, b["y"] + b["height"] * y), page.mouse.up())
        for i in range(2):
            stroke((i * 3 + 1.5) / 18, 0.01, 0.99)
        assert "33" in page.inner_text("#maskNote"), page.inner_text("#maskNote")
        page.click("[data-a=maskTool][data-v='0']")
        stroke(1.5 / 18, 0.01, 0.49)
        assert "24" in page.inner_text("#maskNote"), page.inner_text("#maskNote")
        shot("mask")
        page.click("[data-a=maskTool][data-v='1']")
        for i in range(6):
            stroke((i * 3 + 1.5) / 18, 0.01, 0.99)
        page.click("[data-a=saveMask]")
        page.wait_for_selector("#dlg", state="hidden")
        assert "100" in page.inner_text(f"[data-a=mask][data-v={garden}]")
        page.wait_for_function(level, arg=[garden, False], timeout=10_000)
        page.set_viewport_size({"width": 390, "height": 800})
        page.click(f"[data-a=mask][data-v={garden}]")
        page.wait_for_selector("#mask[data-state=playing]", timeout=30_000)
        shot("phone-mask")
        page.set_viewport_size({"width": 1280, "height": 800})
        page.click("[data-a=clearMask]")
        page.click("[data-a=saveMask]")
        page.wait_for_selector("#dlg", state="hidden")
        page.wait_for_function(level, arg=[garden, True], timeout=10_000)
        print("ignored areas work")
        page.click("nav [data-v=live]")
        page.wait_for_selector(".grid .pic:nth-child(2) .tag:not([hidden])", timeout=12_000)
        page.click("nav [data-v=recordings]")
        page.click(".head [data-v='recordings/settings']")
        page.click(".rcam >> nth=1 >> [data-v$='/off']")
        page.wait_for_selector(".rcam >> nth=1 >> [data-v$='/off'][aria-pressed=true]")
        page.click(".head [data-a=go]")
        page.wait_for_selector("#recCamera")
        page.select_option("#recCamera", index=1)
        page.wait_for_selector(".clip", timeout=20_000)
        page.wait_for_function("() => document.querySelector('.clip img').naturalWidth === 320")
        page.click(".clip")
        page.wait_for_function("() => { const v = document.querySelector('#big video'); return v?.currentTime > 1.2 && v.videoWidth === 1280 }", timeout=20_000)
        seconds = lambda x: sum(int(n) * f for n, f in zip(x.split(":"), (3600, 60, 1)))
        assert 0 <= seconds(page.inner_text("#big .ck")[11:]) - seconds(page.inner_text(".clip b")) <= 5
        assert page.locator(".clip[aria-current]").count() == 1
        # The timeline: preview, dragging, an empty moment and the way back.
        mark = page.locator("#marks .mo").first.bounding_box()
        x, y = mark["x"] + mark["width"] / 2, mark["y"] + mark["height"] / 2
        page.mouse.move(x, y)
        page.wait_for_function("() => { const b = document.querySelector('.bub'); return !b.hidden && b.querySelector('img').naturalWidth === 320 }")
        shot("recordings")
        page.click(".play-tool [data-a=full]")
        page.wait_for_function("() => document.fullscreenElement?.id === 'big'")
        page.wait_for_selector("#big .leave")
        shot("full-screen-recording")
        page.click("#big .leave")
        page.wait_for_function("() => !document.fullscreenElement")
        now = "() => +document.querySelector('#whole').getAttribute('aria-valuenow')"
        page.click("#play")
        page.wait_for_function("() => document.querySelector('#big video').paused")
        page.click(".clip")
        page.click("#play")
        page.wait_for_function("() => document.querySelector('#big video').paused")
        time.sleep(0.5)
        at, strip = page.evaluate(now), page.locator("#strip").bounding_box()
        page.mouse.move(strip["x"] + 300, strip["y"] + 30)
        page.mouse.down()
        for i in range(1, 6):
            page.mouse.move(strip["x"] + 300 - i, strip["y"] + 30)
        page.mouse.up()
        moved = page.evaluate(now) - at
        assert abs(moved - 5 * 600 / strip["width"]) < 1.6, moved
        page.wait_for_function("() => { const v = document.querySelector('#big video'); return !v.seeking && v.currentTime > 2.5 && v.paused }")
        page.locator("#whole").press("ArrowLeft")
        assert abs(page.evaluate(now) - at - moved + 5) <= 1, page.evaluate(now)
        page.locator("#whole").click(position={"x": 1, "y": 20})
        page.wait_for_selector("#gap:not([hidden]) [data-a=skip]")
        shot("timeline-empty")
        page.click("#gap [data-a=skip]")
        page.wait_for_function("() => { const v = document.querySelector('#big video'); return document.querySelector('#gap').hidden && v.videoWidth === 1280 }")
        page.click("[data-a=speed]")
        assert page.evaluate("() => document.querySelector('#big video').playbackRate") == 4
        # Downloads: with the clock drawn in, and the file as it is.
        page.click("#save")
        shot("download")
        with page.expect_download(timeout=60_000) as d:
            page.click("#saveClip .pri")
        name, size = page.inner_text("#saveTime"), os.path.getsize(d.value.path())
        assert d.value.suggested_filename.startswith("garden-2") and size > 50_000, (d.value.suggested_filename, size)
        d.value.save_as("shots/clock.mp4")
        page.wait_for_selector("#saveClip a[href$='/file']")
        shot("download-ready")
        page.click("#saveClip [data-a=close]")
        page.click("#save")
        page.uncheck("#saveClip [name=clock]")
        with page.expect_download() as d:
            page.click("#saveClip .pri")
        assert os.path.getsize(d.value.path()) > 50_000 and page.is_hidden("#dlg")
        page.locator("#whole").press(" ")
        page.wait_for_function("() => !document.querySelector('#big video').paused")
        page.click("[data-a=all][data-v=true]")
        page.wait_for_function("() => document.querySelector('.clip')?.textContent.includes('Garden')")
        page.click("[data-a=all][data-v=false]")
        page.wait_for_selector(".clip")
        page.click("[data-a=day][data-v='-1']")
        page.wait_for_selector("#clips p")
        assert page.locator(".clip").count() == 0 and page.is_visible("#gap")
        page.click("[data-a=day][data-v='1']")
        page.wait_for_selector(".clip")

        # A user who may only see one place, in Bulgarian, without access to the settings.
        page.click("nav [data-v=settings]")
        page.click("[data-a=editUser][data-v='']")
        page.fill("#user [name=name]", "guest")
        page.fill("#user [name=password]", "guest password")
        page.select_option("#user [name=lang]", "bg")
        page.select_option("#user [name=limited]", "yes")
        page.click("#user .pri")
        page.wait_for_function("() => document.querySelector('#user .err').textContent")
        page.check("#user [name=places]")
        page.locator("#user .acts").scroll_into_view_if_needed()
        shot("user")
        page.click("#user .pri")
        page.wait_for_selector("#dlg", state="hidden")
        page.locator(".t-users").scroll_into_view_if_needed()
        shot("users")
        home(page, shot)
        other = chrome.new_context(viewport={"width": 390, "height": 800}, locale="en-GB")
        guest = other.new_page()
        guest.on("pageerror", lambda e: problems.append(str(e)))
        guest.goto(BASE)
        guest.fill("[name=name]", "guest")
        guest.fill("[name=password]", "guest password")
        guest.click("#gate .pri")
        guest.wait_for_function(playing, timeout=30_000)
        assert guest.locator(".grid .nm").all_inner_texts() == ["Garden"] and guest.evaluate("() => document.documentElement.lang") == "bg"
        guest.screenshot(path="shots/guest-grid.png")
        assert guest.locator("nav button").count() == 2, "recordings without permission"
        guest.click("nav [data-v=settings]")
        guest.wait_for_selector(".solo")
        assert not guest.locator(".t-cams, .t-places, .t-users, .fab").count()
        guest.screenshot(path="shots/guest-settings.png")
        guest.click("[data-a=password]")
        guest.fill("#password [name=old]", "guest password")
        guest.fill("#password [name=password]", "a better password")
        guest.click("#password .pri")
        guest.wait_for_selector("#dlg", state="hidden")
        guest.click("nav [data-v=live]")
        guest.wait_for_selector(".grid")
        guest.wait_for_function(playing, timeout=30_000)
        # Removing the user stops the video at once and leads back to the login page.
        page.click(".t-users .open >> nth=1")
        page.click("[data-a=removeUser]")
        page.click("[data-a=removeUserNow]")
        page.wait_for_selector("#dlg", state="hidden")
        guest.wait_for_function("() => !document.querySelector('.pic[data-state=playing]')", timeout=12_000)
        guest.wait_for_selector("#gate", timeout=20_000)
        other.close()
        page.click("nav [data-v=live]")
        page.wait_for_selector(".grid")
        page.click(".grid .pic >> nth=1")
        page.wait_for_selector("#big")
        page.wait_for_function(playing, timeout=30_000)

        idle.wait_for_timeout(max(100, (left + 33 - time.time()) * 1000))
        assert all(x.is_closed() for x in fresh), "still connected after leaving"
        idle.click("nav [data-v=live]")
        idle.wait_for_selector(".grid")
        idle.wait_for_function(playing, timeout=30_000)
        assert idle.evaluate(moving), "standing still after a long break"
        idle.close()

        sh("docker", "stop", "-t", "1", "camera")
        page.wait_for_selector(".msg:not([hidden])", timeout=70_000)
        shot("offline")
        sh("docker", "start", "camera")
        page.wait_for_function(playing, timeout=60_000)
        print("came back on its own")

        # The camera that always records: videos of a minute, with the movement marked.
        page.click("nav [data-v=recordings]")
        page.wait_for_selector("#recCamera")
        page.select_option("#recCamera", index=0)
        page.wait_for_selector(".clip", timeout=70_000)
        page.click(".clip >> nth=-1")
        page.wait_for_function("() => { const v = document.querySelector('#big video'); return v.videoWidth === 640 && v.currentTime > 0.5 }", timeout=20_000)
        assert page.locator("#marks .calm").count() and page.locator("#near .calm").count()
        page.click("[data-a=all][data-v=true]")
        page.wait_for_selector(".clip")
        time.sleep(1)
        shot("timeline-always")
        page.click("#save")
        page.click("[data-a=part][data-v=whole]")
        whole = page.inner_text("#saveTime")
        page.click("[data-a=part][data-v=move]")
        assert page.inner_text("#saveTime") != whole
        shot("download-always")
        with page.expect_download(timeout=60_000) as d:
            page.click("#saveClip .pri")
        d.value.save_as("shots/clock-always.mp4")
        page.click("#saveClip [data-a=close]")
        page.click("[data-a=all][data-v=false]")
        page.wait_for_selector(".clip")

        page.set_viewport_size({"width": 390, "height": 800})
        page.evaluate("() => localStorage.clear()")
        page.goto(BASE + "/#settings")
        page.click("[data-a=tab][data-v=places]")
        shot("phone-places")
        page.click("[data-a=tab][data-v=cams]")
        shot("phone-cameras")
        page.click("[data-a=tab][data-v=users]")
        shot("phone-users")
        page.click("[data-a=tab][data-v=gen]")
        page.select_option("#lang", "bg")
        page.click("[data-a=theme][data-v=dark]")
        page.wait_for_function("() => document.documentElement.lang === 'bg'")
        time.sleep(1)
        shot("phone-settings")
        assert re.fullmatch(r"Mirilla \d+\.\d+\.\d+", page.inner_text("#version")), page.inner_text("#version")
        page.reload()
        page.wait_for_function("() => document.documentElement.lang === 'bg' && document.documentElement.dataset.th === 'dark'")
        page.goto(BASE + "/#live")
        page.wait_for_function(playing, timeout=30_000)
        page.set_viewport_size({"width": 360, "height": 800})
        for language in ("en", "es", "bg"):
            page.goto(BASE + "/#settings")
            page.wait_for_selector("[data-a=tab][data-v=gen]")
            page.click("[data-a=tab][data-v=gen]")
            page.select_option("#lang", language)
            page.wait_for_function(f"() => document.documentElement.lang === '{language}'")
            time.sleep(0.3)
            assert page.evaluate("() => [document.documentElement, document.querySelector('main'), ...document.querySelectorAll('.stab button')].every(e => e.scrollWidth <= e.clientWidth + 1)"), language
        shot("phone-narrow")
        for language in ("en", "es", "bg"):
            page.goto(BASE + "/#settings")
            page.wait_for_selector("[data-a=tab][data-v=gen]")
            page.click("[data-a=tab][data-v=gen]")
            page.select_option("#lang", language)
            page.wait_for_function(f"() => document.documentElement.lang === '{language}'")
            for part, ready in (("recordings", ".clip"), ("recordings/settings", ".rcam")):
                page.goto(f"{BASE}/#{part}")
                page.wait_for_selector(ready)
                assert page.evaluate("() => [document.documentElement, document.querySelector('main')].every(e => e.scrollWidth <= e.clientWidth + 1)"), (part, language)
        shot("phone-recording-settings")
        page.goto(BASE + "/#recordings")
        page.click(".clip")
        try:
            page.wait_for_function("() => document.querySelector('#big video')?.currentTime > 0.5", timeout=20_000)
        finally:
            shot("phone-recordings")
            print("seconds player", page.evaluate("() => { const v = document.querySelector('#big video'); return [v.src, v.currentTime, v.duration, v.paused, v.readyState, v.networkState, v.error?.message, document.querySelector('#gap').textContent, document.querySelector('.clip').dataset.v] }"))
        assert page.evaluate("() => document.querySelector('.play-tool').clientHeight") < 90, "buttons in two rows"
        page.set_viewport_size({"width": 390, "height": 800})
        page.goto(BASE + "/#live")
        page.wait_for_selector(".grid")
        page.wait_for_function(playing, timeout=30_000)
        assert "2 от 2" in page.inner_text("#count"), page.inner_text("#count")
        shot("phone-grid")
        # One camera: the video stays in its frame, and every button can be reached.
        page.click(".grid .pic >> nth=0")
        page.wait_for_selector("#big")
        page.wait_for_function(playing, timeout=30_000)
        shot("phone-camera")
        frame, video = page.locator("#big").bounding_box(), page.locator("#big video").bounding_box()
        assert all(abs(frame[k] - video[k]) < 1.5 for k in frame) and frame["height"] < 400, (frame, video)
        first = page.inner_text(".head h1")
        page.click(".tool [data-a=step] >> nth=1", timeout=5000)
        page.wait_for_function("n => document.querySelector('.head h1').textContent !== n", arg=first)
        page.click(".tool [data-a=full]", timeout=5000)
        page.click("#big .leave", timeout=5000)
        page.wait_for_function("() => !document.fullscreenElement")
        page.click(".head [data-a=go] >> nth=0", timeout=5000)
        page.wait_for_selector(".grid")
        assert not problems, problems
        chrome.close()


try:
    sh("docker", "network", "create", "smoke")
    sh("docker", "run", "-d", "--name", "camera", "--network", "smoke", "alexxit/go2rtc:1.11.0", "go2rtc", "-config", CAMERA)
    sh("docker", "run", "-d", "--name", "mirilla", "--network", "smoke", "-p", "8080:8080", "-p", "20005:20005/udp", "mirilla")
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
    browser()
    # A restart in the middle of a recording must not lose it.
    garden = api("GET", "/api/cameras")[1]["cameras"][1]["id"]
    assert api("PUT", f"/api/cameras/{garden}/recording", {"record": True, "sensitivity": 9})[0] == 200
    clips = lambda: [c for d in (0, 1) for c in api("GET", f"/api/clips?camera={garden}&zone=UTC&day={time.strftime('%Y-%m-%d', time.gmtime(time.time() - d * 86400))}")[1]["clips"]]
    before = len(clips())
    for _ in range(30):
        if api("GET", "/api/recording")[1]["cameras"].get(garden, {}).get("state") == "recording":
            break
        time.sleep(1)
    else:
        raise AssertionError("never recorded")
    time.sleep(5)
    assert len(clips()) == before
    stopped = time.time() * 1000
    sh("docker", "restart", "-t", "5", "mirilla")
    for _ in range(20):
        time.sleep(1)
        try:
            saved = [c for c in clips() if c["start"] < stopped]
        except OSError:
            continue
        if len(saved) > before:
            break
    print("recorded", [(c["camera"] == garden, c["length"], c["size"]) for c in saved])
    assert len(saved) == before + 1 and all(c["camera"] == garden and c["length"] > 4000 for c in saved), saved
    for c in saved:
        tokyo = time.strftime("%Y%m%d_%H%M%S", time.gmtime(c["start"] // 1000 + 9 * 3600))
        day = time.strftime("%Y-%m-%d", time.gmtime(c["start"] // 1000))
        file = f"/data/recordings/garden/{day}/garden-{tokyo}.mp4"
        what = json.loads(sh("docker", "exec", "mirilla", "ffprobe", "-v", "error", "-show_entries", "stream=codec_name:format=duration", "-of", "json", file))
        assert [s["codec_name"] for s in what["streams"]] == ["h264", "aac"] and abs(float(what["format"]["duration"]) * 1000 - c["length"]) < 700, what
        assert not sh("docker", "exec", "mirilla", "ffmpeg", "-v", "error", "-i", file, "-f", "null", "-"), "damaged video"
    assert api("PUT", f"/api/cameras/{garden}/recording", {"record": False, "sensitivity": 9})[0] == 200
    # Recorded all the time: a file is closed after a minute.
    whole = []
    for _ in range(45):
        whole = sorted((c for d in (0, 1) for c in api("GET", f"/api/clips?camera={cam['id']}&zone=UTC&day={time.strftime('%Y-%m-%d', time.gmtime(time.time() - d * 86400))}")[1]["clips"]), key=lambda c: c["start"])
        whole = list({c["start"]: c for c in whole}.values())
        if any(c["length"] > 58_000 for c in whole):
            break
        time.sleep(2)
    print("always", [(c["length"], c.get("moves")) for c in whole])
    assert any(c["length"] > 58_000 for c in whole) and all(c["always"] and c["length"] <= 60_500 for c in whole) and any(c.get("moves") for c in whole)
    sh("docker", "exec", "mirilla", "sh", "-c", "test -z \"$(ls /data/recordings/unfinished | grep json | grep -v " + cam["id"] + ")\"")
    # What the downloads with a clock look like.
    for f in ("clock", "clock-always"):
        sh("docker", "cp", f"shots/{f}.mp4", f"mirilla:/tmp/{f}.mp4")
        sh("docker", "exec", "-u", "0", "mirilla", "ffmpeg", "-v", "error", "-ss", "1.5", "-i", f"/tmp/{f}.mp4", "-frames:v", "1", "-y", f"/tmp/{f}.png")
        sh("docker", "cp", f"mirilla:/tmp/{f}.png", f"shots/{f}.png")
        os.remove(f"shots/{f}.mp4")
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
