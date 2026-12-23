package record

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"strconv"
	"time"
)

// Sizes are the ways to save a video: as the camera sent it, or converted to
// H.265 with this many bits per second for a 1920 x 1080 picture.
var Sizes = map[string]float64{"original": 0, "small": 1.5e6, "smallest": 1e6}

// backlog is how many clips may wait for the graphics chip. Beyond that they
// keep their original size, so recording never falls behind.
const backlog = 8

const encoder = "hevc_vaapi"

// findEncoder looks for a graphics chip that can write H.265. The processor
// alone would be too slow for several cameras.
func findEncoder(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	device := os.Getenv("MIRILLA_GPU")
	if device == "" {
		device = "/dev/dri/renderD128"
	}
	if _, err := os.Stat(device); err != nil {
		return ""
	}
	args := append([]string{"-vaapi_device", device, "-f", "lavfi", "-i", "testsrc2=size=640x360:rate=10:duration=1", "-vf", "format=nv12,hwupload"}, quality(5e5)...)
	if err := ffmpeg(ctx, append(args, "-f", "null", "-")...); err != nil {
		slog.Warn("the graphics chip can't make videos smaller", "err", err)
		return ""
	}
	slog.Info("the graphics chip can make videos smaller", "device", device)
	return device
}

func quality(bits float64) []string {
	n := func(f float64) string { return strconv.Itoa(int(f)) }
	return []string{"-c:v", encoder, "-rc_mode", "QVBR", "-global_quality", "27", "-b:v", n(bits), "-maxrate", n(bits * 1.5), "-bufsize", n(bits * 3), "-g", "100"}
}

// bitsFor gives larger pictures more bits, but not in proportion: their detail
// is finer.
func bitsFor(size string, v video) float64 {
	return Sizes[size] * math.Pow(float64(v.width*v.height)/(1920*1080), .75)
}

// squeeze writes a smaller version of a recorded stream. It fails when that is
// not possible or not worth it; the caller then keeps the original.
func (l *Library) squeeze(ctx context.Context, file, to, size string, v video, extra []string) error {
	bits := bitsFor(size, v)
	s, err := os.Stat(file)
	if err != nil {
		return err
	}
	if v.width == 0 || v.length <= 0 || float64(s.Size()*8)/v.length.Seconds() < bits*1.25 {
		return errors.New("already small")
	}
	device := *l.device.Load()
	var problem error
	// Some cameras send video the chip can't decode; the processor can.
	for _, decode := range [][]string{
		{"-hwaccel", "vaapi", "-hwaccel_device", device, "-hwaccel_output_format", "vaapi", "-i", file},
		{"-vaapi_device", device, "-i", file, "-vf", "format=nv12,hwupload"},
	} {
		limit, cancel := context.WithTimeout(ctx, time.Minute+v.length)
		args := append(append(decode, "-map", "0"), quality(bits)...)
		args = append(append(args, "-c:a", "copy", "-tag:v", "hvc1"), extra...)
		err := ffmpeg(limit, append(args, "-y", to)...)
		cancel()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err == nil {
			err = sameLength(ctx, to, v)
		}
		if err == nil {
			if made, err := os.Stat(to); err != nil || made.Size() >= s.Size() {
				return errors.New("not smaller")
			}
			return nil
		}
		problem = err
	}
	return problem
}

func sameLength(ctx context.Context, file string, v video) error {
	made, err := inspect(ctx, file)
	if err != nil {
		return err
	}
	if made.codec != "hevc" || (made.length-v.length).Abs() > time.Second {
		return fmt.Errorf("the smaller video is wrong: %s, %s instead of %s", made.codec, made.length, v.length)
	}
	return nil
}

// CanSqueeze tells whether videos can be made smaller here.
func (l *Library) CanSqueeze() bool { d := l.device.Load(); return d != nil && *d != "" }
