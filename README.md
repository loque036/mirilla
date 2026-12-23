# Mirilla

A small, simple viewer and recorder for home cameras. *Mirilla* is Spanish for the peephole in a door.

> **Early days.** Live view is being built and tested now. Recording doesn't exist yet, so don't rely on Mirilla for security.

## What it aims to be

- **Light.** The camera's video is passed on and stored as it is, not converted. The clock is drawn by the player.
- **Simple.** Everything is set up in the browser. No configuration files.
- **Reliable.** When a camera or the network drops, the picture comes back on its own.

## Plan

1. **Live view:** camera grid, single camera, sound, clock, login, adding and testing cameras *(in progress)*
2. **Recording:** motion detection, MP4 clips with sound, automatic clean-up
3. **Playback:** a timeline per day, previews, clip download with the clock drawn in
4. **Doorbells:** ring notifications and talking to the visitor, starting with TP-Link Tapo
5. **Android app**

English, Spanish and Bulgarian are included. Object and face recognition are not planned.

## Try it

You need Docker and a camera with an RTSP address.

```sh
git clone https://github.com/loque036/mirilla
cd mirilla
docker compose up -d --build
```

Open `http://<your server>:8080` and create the first user straight away: until then, anyone who can reach the page can do it. To use Mirilla from outside your home, put it behind a VPN or an HTTPS reverse proxy that passes WebSocket connections.

Everything is stored in the `/data` volume, including camera passwords, which must be readable by Mirilla to connect. Keep that volume and its backups private.

## Add a language

Copy [`web/i18n/en.json`](web/i18n/en.json), translate the right-hand side, and add the language to [`web/js/i18n.js`](web/js/i18n.js). A test checks that no text is missing.

## How it works

One Go program serves the web app and its API, using only Go's standard library. [go2rtc](https://github.com/AlexxIT/go2rtc) holds the camera connections, and FFmpeg's `ffprobe` tests new cameras. Both are included in the container image.

## License

[MIT](LICENSE). go2rtc is MIT; FFmpeg in the image has [its own licence](https://ffmpeg.org/legal.html).
