// Plays one live camera in a <video>, and gets itself going again whenever
// the picture stops: lost network, camera restart, sleeping phone.

const CODECS = [
  'avc1.640029', 'avc1.64002A', 'avc1.640033', // H.264
  'hvc1.1.6.L153.B0', // H.265
  'mp4a.40.2', 'mp4a.40.5', 'flac', 'opus',
];
const Source = window.ManagedMediaSource || window.MediaSource;
const STUCK = 10_000; // restart after this long without a new picture
const LATE = 3; // jump to live when this many seconds behind
const KEEP = 30_000; // stay connected this long while nobody can see the picture

export class Player {
  /**
   * @param {HTMLVideoElement} video
   * @param {string} path address of the live stream
   * @param {(state: 'waiting'|'playing'|'unsupported') => void} onState
   * @param {() => void} onClose called while the last picture is still there
   */
  constructor(video, path, onState, onClose) {
    this.video = video;
    this.path = path;
    this.onState = onState;
    this.onClose = onClose;
    this.away = false;
    this.idle = document.hidden;
    this.tries = 0;
    this.stopped = false;
    video.muted = true;
    video.playsInline = true;
    video.disableRemotePlayback = true;
    this.onVisible = () => this.show(!this.away);
    document.addEventListener('visibilitychange', this.onVisible);
    video.addEventListener('timeupdate', () => this.check());
    this.timer = setInterval(() => this.check(), 1000);
    if (!this.idle) this.open();
  }

  // Out of sight the picture only pauses, so that it is back at once. After a
  // while the connection is closed too.
  show(on) {
    this.away = !on;
    const idle = this.away || document.hidden;
    if (this.stopped || idle === this.idle) return;
    this.idle = idle;
    clearTimeout(this.leaving);
    if (idle) {
      this.video.pause();
      this.leaving = setTimeout(() => this.retry(), KEEP);
      return;
    }
    this.tries = 0;
    this.moved = Date.now();
    // Nothing came in for a while: the device slept and the connection is dead.
    if (!this.ws || (this.buffer && Date.now() - this.heard > 3000)) this.open();
    else this.follow();
  }

  stop() {
    this.stopped = true;
    clearInterval(this.timer);
    clearTimeout(this.leaving);
    document.removeEventListener('visibilitychange', this.onVisible);
    this.close();
  }

  setState(s) {
    if (s !== this.state) this.onState((this.state = s));
  }

  open() {
    this.close();
    if (this.stopped) return;
    if (!Source) return this.setState('unsupported');
    if (this.state !== 'unsupported') this.setState('waiting');

    const ms = new Source();
    const ws = new WebSocket(location.origin.replace(/^http/, 'ws') + this.path);
    ws.binaryType = 'arraybuffer';
    Object.assign(this, { ms, ws, buffer: null, queue: [], moved: Date.now(), heard: Date.now(), last: 0 });

    const current = () => this.ws === ws;
    const hello = () => {
      if (!current() || ms.readyState !== 'open' || ws.readyState !== WebSocket.OPEN) return;
      const known = CODECS.filter((c) => Source.isTypeSupported(`video/mp4; codecs="${c}"`));
      ws.send(JSON.stringify({ type: 'mse', value: known.join() }));
    };
    ms.addEventListener('sourceopen', hello, { once: true });
    ws.onopen = hello;
    ws.onclose = () => current() && this.retry();
    ws.onmessage = (e) => {
      if (!current()) return;
      this.heard = Date.now();
      if (typeof e.data === 'string') this.message(JSON.parse(e.data));
      else {
        this.queue.push(e.data);
        this.feed();
      }
    };
    this.url = URL.createObjectURL(ms);
    this.video.src = this.url;
  }

  message(m) {
    if (m.type === 'error') {
      if (/codec/i.test(m.value)) {
        // This device can't play the camera's video: no point in trying often.
        this.setState('unsupported');
        this.tries = 6;
      }
      return this.retry();
    }
    if (m.type !== 'mse' || this.buffer) return;
    try {
      this.buffer = this.ms.addSourceBuffer(m.value);
      this.buffer.mode = 'segments';
      this.buffer.addEventListener('updateend', () => this.feed());
    } catch {
      this.setState('unsupported');
      this.retry();
    }
  }

  feed() {
    const b = this.buffer;
    if (!b || b.updating || this.ms.readyState !== 'open') return;
    try {
      const r = b.buffered;
      if (r.length && r.end(r.length - 1) - r.start(0) > 40) {
        return b.remove(0, r.end(r.length - 1) - 15);
      }
      if (this.queue.length) b.appendBuffer(this.queue.shift());
      this.follow();
    } catch {
      this.retry();
    }
  }

  // Stay close to live: slightly faster when a little late, jump when very late.
  follow() {
    if (this.idle) return;
    const v = this.video;
    const r = v.buffered;
    if (!r.length) return;
    const end = r.end(r.length - 1);
    const late = end - v.currentTime;
    if (late > LATE || late < 0 || v.currentTime < r.start(r.length - 1)) {
      v.currentTime = Math.max(r.start(r.length - 1), end - 0.5);
    }
    v.playbackRate = late > 1.5 ? 1.1 : 1;
    if (v.paused) v.play().catch(() => {});
  }

  check() {
    if (!this.ws || this.idle) return;
    const t = this.video.currentTime;
    if (t !== this.last) {
      this.last = t;
      this.moved = Date.now();
      if (t > 0) {
        this.tries = 0;
        this.setState('playing');
      }
    } else if (Date.now() - this.moved > STUCK) this.retry();
  }

  retry() {
    this.close();
    if (this.stopped) return;
    if (this.state !== 'unsupported') this.setState('waiting');
    if (this.idle) return; // show() connects again
    this.wait = setTimeout(() => this.open(), Math.min(1000 * 2 ** this.tries++, 30_000));
  }

  close() {
    clearTimeout(this.wait);
    const ws = this.ws;
    this.ws = this.buffer = null;
    this.queue = [];
    ws?.close();
    if (this.url) {
      this.onClose();
      URL.revokeObjectURL(this.url);
      this.url = '';
      this.video.removeAttribute('src');
      this.video.load();
    }
  }
}
