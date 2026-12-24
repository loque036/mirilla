// Sends what the microphone hears to a doorbell.

export class Mic {
  /**
   * @param {string} path where to send the sound
   * @param {(state: 'connecting'|'on'|'off', error?: string) => void} onState
   */
  constructor(path, onState) {
    this.path = path;
    this.onState = onState;
    this.start();
  }

  async start() {
    this.onState('connecting');
    // Browsers only offer the microphone on https:// pages and on this device.
    if (!navigator.mediaDevices?.getUserMedia) return this.stop('talk_secure');
    this.audio = new AudioContext(); // right after the tap, or it stays silent
    try {
      const stream = await navigator.mediaDevices.getUserMedia({
        audio: { echoCancellation: true, noiseSuppression: true, autoGainControl: true },
      });
      this.stream = stream;
      if (this.over) return this.release();
      await this.audio.audioWorklet.addModule('/js/voice.js');
      await this.audio.resume();
    } catch (e) {
      return this.stop(e.name === 'NotFoundError' ? 'talk_no_mic' : 'talk_mic');
    }
    if (this.over) return this.release();

    const ws = new WebSocket(location.origin.replace(/^http/, 'ws') + this.path);
    this.ws = ws;
    let open = false;
    ws.onmessage = (e) => {
      const m = JSON.parse(e.data);
      if (m.error) return this.stop(m.error);
      open = true;
      this.onState('on');
    };
    ws.onclose = () => this.stop('talk_ended');

    // Only what a telephone carries survives; the rest would become noise.
    let node = this.audio.createMediaStreamSource(this.stream);
    for (const [type, frequency] of [['highpass', 150], ['lowpass', 3400], ['lowpass', 3400]]) {
      const filter = this.audio.createBiquadFilter();
      Object.assign(filter, { type });
      filter.frequency.value = frequency;
      node = node.connect(filter);
    }
    const voice = new AudioWorkletNode(this.audio, 'voice', { numberOfOutputs: 0, channelCount: 1, channelCountMode: 'explicit' });
    node.connect(voice);
    voice.port.onmessage = (e) => {
      // Behind on a bad connection: leave some out rather than talk late.
      if (open && ws.readyState === WebSocket.OPEN && ws.bufferedAmount < 4000) ws.send(e.data);
    };
  }

  stop(error) {
    if (this.over) return;
    this.over = true;
    this.release();
    this.onState('off', error);
  }

  release() {
    this.stream?.getTracks().forEach((track) => track.stop());
    if (this.audio?.state !== 'closed') this.audio?.close();
    if (this.ws) this.ws.onclose = this.ws.onmessage = null;
    this.ws?.close();
  }
}
