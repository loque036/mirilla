package talk

import "encoding/binary"

// The doorbell wants its sound inside an MPEG transport stream with one track.

const (
	packet = 188
	pmt    = 0x1000
	track  = 0x100
	alaw   = 0x90 // TP-Link's own number for A-law
	first  = 0x4000
)

func tables() []byte {
	programs := []byte{0, 1, 0xE0 | pmt>>8, pmt & 0xFF}
	tracks := []byte{0xFF, 0xFF, 0xF0, 0, alaw, 0xE0 | track>>8, track & 0xFF, 0xF0, 0}
	return append(table(0, 0, programs), table(pmt, 2, tracks)...)
}

func table(pid uint16, id byte, body []byte) []byte {
	b := binary.BigEndian.AppendUint16([]byte{0x47}, first|pid)
	b = append(b, 0x10, 0)
	from := len(b)
	b = append(b, id)
	b = binary.BigEndian.AppendUint16(b, 0xB000|uint16(len(body)+9))
	b = append(b, 0, 1, 0xC1, 0, 0)
	b = append(b, body...)
	b = binary.BigEndian.AppendUint32(b, crc(b[from:]))
	for len(b) < packet {
		b = append(b, 0xFF)
	}
	return b
}

func crc(b []byte) uint32 {
	c := ^uint32(0)
	for _, x := range b {
		c ^= uint32(x) << 24
		for range 8 {
			if c&(1<<31) != 0 {
				c = c<<1 ^ 0x04C11DB7
			} else {
				c <<= 1
			}
		}
	}
	return c
}

// packer numbers the packets of the track.
type packer struct{ n byte }

func (p *packer) pack(at int, sound []byte) []byte {
	t := uint64(at) * 90_000 / Rate
	data := binary.BigEndian.AppendUint16([]byte{0, 0, 1, 0xC0}, uint16(len(sound)+8))
	data = append(data, 0x80, 0x80, 5,
		0x21|byte(t>>29)&0xE, byte(t>>22), byte(t>>14)|1, byte(t>>7), byte(t<<1)|1)
	data = append(data, sound...)
	var out []byte
	for flag := uint16(first); len(data) > 0; flag = 0 {
		out = append(out, 0x47)
		out = binary.BigEndian.AppendUint16(out, flag|track)
		n := min(len(data), packet-4)
		if pad := packet - 5 - n; pad >= 0 {
			out = append(out, 0x30|p.n, byte(pad))
			for i := range pad {
				if i == 0 {
					out = append(out, 0)
				} else {
					out = append(out, 0xFF)
				}
			}
		} else {
			out = append(out, 0x10|p.n)
		}
		out = append(out, data[:n]...)
		data = data[n:]
		p.n = (p.n + 1) & 15
	}
	return out
}
