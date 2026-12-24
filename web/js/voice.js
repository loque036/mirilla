// Runs next to the microphone: 8000 samples a second, one A-law byte each.

const RATE = 8000;
const PART = 320; // 40 ms

function alaw(v) {
  const sign = v >= 0 ? 0x80 : 0;
  const x = Math.min(Math.abs(Math.round(v * 32767)), 32635);
  const e = Math.max(32 - Math.clz32(x) - 8, 0);
  return (sign | (e << 4) | ((x >> (e ? e + 3 : 4)) & 15)) ^ 0x55;
}

registerProcessor('voice', class extends AudioWorkletProcessor {
  constructor() {
    super();
    this.part = new Uint8Array(PART);
    this.n = this.sum = this.count = this.phase = 0;
  }

  process([input]) {
    for (const v of input[0] || []) {
      this.sum += v;
      this.count++;
      this.phase += RATE;
      if (this.phase < sampleRate) continue;
      this.phase -= sampleRate;
      this.part[this.n++] = alaw(this.sum / this.count);
      this.sum = this.count = 0;
      if (this.n < PART) continue;
      this.port.postMessage(this.part.buffer, [this.part.buffer]);
      this.part = new Uint8Array(PART);
      this.n = 0;
    }
    return true;
  }
});
