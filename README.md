# Mirilla

A small, simple viewer and recorder for home cameras. *Mirilla* is Spanish for the peephole in a door.

> **Early days.** Live view and recording work, but recording is new, so don't rely on Mirilla alone for security yet.

## What it aims to be

- **Light.** The camera's video is passed on and stored as it is, not converted. The clock is drawn by the player.
- **Simple.** Everything is set up in the browser. No configuration files.
- **Reliable.** When a camera or the network drops, the picture comes back on its own.

## Plan

1. **Live view:** camera grid, single camera, sound, clock, login, places with their own time, users *(done)*
2. **Recording:** on movement or all the time, MP4 files with sound, automatic clean-up *(new)*
3. **Playback:** a timeline per day with previews, downloads of a movement or a whole file, with the clock drawn in if you like *(new)*
4. **Doorbells:** ring notifications and talking to the visitor, for TP-Link Tapo *(new)*
5. **Android app:** [Mirilla for Android](https://github.com/loque036/mirilla-android), for phones and tablets *(new)*
6. **Home Assistant:** [Mirilla for Home Assistant](https://github.com/loque036/mirilla-homeassistant) *(new)*

English, Spanish and Bulgarian are included. Object and face recognition are not planned.

## Try it

You need Docker and a camera with an RTSP address.

```sh
git clone https://github.com/loque036/mirilla
cd mirilla
docker compose up -d --build
```

Open `http://<your server>:8080` and create the first user straight away: until then, anyone who can reach the page can do it. To use Mirilla from outside your home, put it behind a VPN or an HTTPS reverse proxy that passes WebSocket connections.

## Recording

Open **Recordings**, then the settings button, and choose for each camera: off, on movement, or always. On movement, a clip starts a few seconds before something moves. With always, everything is saved and the timeline marks where something moved. The bar next to each camera shows the movement right now, so you can set the sensitivity while somebody walks past. Under **Ignored areas** you paint over what moves but doesn’t matter, such as trees or a road.

- The original video is saved as MP4 without converting it. Cameras must send H.264 or H.265.
- **Video size** can make new recordings smaller by converting them to H.265 on an Intel or AMD graphics chip. Give the container the chip (`devices: ["/dev/dri:/dev/dri"]`) and the group that owns `/dev/dri/renderD128` (`group_add`). Set `MIRILLA_GPU` if it has another name. A video that can’t be converted, or wouldn’t get smaller, stays as it is.
- Movement is searched for in the low-resolution stream. Without one, the full picture has to be decoded, which takes much more processor time.
- No file gets longer than 5 minutes, or the time you choose (1 to 60); the recording continues in the next one. A file can be watched once it is finished.
- Recordings are deleted after 14 days, or the time you choose. When less than 5 % of the disk is free (at least 1 GB, at most 20 GB), the oldest go first.
- They are saved in `/data/recordings` as, for example, `front_door/2026-12-23/front_door-20261223_233506.mp4`. The time in the name is the camera's own; the folder's date is the server's, so set the `TZ` variable to your time zone (UTC otherwise). You can copy the files anywhere, but don't rename or move them. The small pictures for the list are in the hidden folder `.pictures`.
- To use another disk, mount it in the container and set `MIRILLA_RECORDINGS` to its path. The files belong to user 1000.

## Doorbells

Mirilla can tell you when somebody presses a Tapo doorbell (tried with a D235). Enter the doorbell's own address in the camera's settings. Everybody who has Mirilla open and may see that camera gets a message with a sound, and the press counts as movement.

The doorbell announces a press to its own network, on UDP port 20005. Broadcasts like that don't reach a container with its own network, or another VLAN. Run a second copy of Mirilla where they do arrive, for example with `network_mode: host`, that passes them on:

```sh
mirilla forward 192.168.1.10:20006
```

and publish that port for the main one with `ports: ["20006:20005/udp"]`. TP-Link doesn't document any of this, so an update of the doorbell can end it. Only open the port inside your home network: anybody who reaches it can make the doorbell ring.

### Talking to visitors

Enter the password of your Tapo account in the camera's settings too. The camera's page and the message about a ring then have a **Talk** button. Everybody who may see the camera can use it, one at a time.

- Browsers only allow the microphone on `https://` pages, so put Mirilla behind an HTTPS reverse proxy.
- Mirilla logs in to the doorbell on TCP port 8800, inside your network. It doesn't save the password, only the SHA-256 hash of it that the doorbell asks for. Treat your settings file as secret all the same: the hash is enough to log in to your Tapo devices at home.
- The Tapo app may have to allow this first, under Third-Party Compatibility.

## Home Assistant

[Mirilla for Home Assistant](https://github.com/loque036/mirilla-homeassistant) adds each camera with its live video, a motion sensor, a recording switch and, for doorbells, an event when somebody rings. It logs in with an access key, which you make under **Settings → Users → Access keys**. A key shows all cameras live and switches recording on and off, but can't open recordings or settings.

## Your data

Everything is stored in the `/data` volume, including camera passwords, which must be readable by Mirilla to connect. Keep that volume and its backups private.

## Add a language

Copy [`web/i18n/en.json`](web/i18n/en.json), translate the right-hand side, and add the language to [`web/js/i18n.js`](web/js/i18n.js). A test checks that no text is missing.

## How it works

One Go program serves the web app and its API, using only Go's standard library. [go2rtc](https://github.com/AlexxIT/go2rtc) holds the camera connections, and FFmpeg tests new cameras, decodes the small pictures for motion detection and writes the MP4 files. Both are included in the container image.

## License

[MIT](LICENSE). go2rtc is MIT; FFmpeg in the image has [its own licence](https://ffmpeg.org/legal.html).
