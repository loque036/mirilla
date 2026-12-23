// Package media talks to cameras: it checks addresses, tests streams and runs
// go2rtc, which holds the camera connections.
package media

import (
	"errors"
	"net"
	"net/url"
	"strings"

	"github.com/loque036/mirilla/internal/store"
)

var ErrAddress = errors.New("bad_address")

// ParseAddress checks a camera address and takes any login out of it. Only
// RTSP is allowed: go2rtc also understands addresses that run commands.
func ParseAddress(raw string) (clean, user, pass string, err error) {
	raw = strings.TrimSpace(raw)
	// go2rtc would fill in ${NAME} from the environment.
	if strings.ContainsAny(raw, "\r\n") || strings.Contains(raw, "${") {
		return "", "", "", ErrAddress
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "rtsp" && u.Scheme != "rtsps") || u.Hostname() == "" || u.Opaque != "" {
		return "", "", "", ErrAddress
	}
	if u.User != nil {
		user = u.User.Username()
		pass, _ = u.User.Password()
	}
	u.User, u.Fragment, u.RawFragment = nil, "", ""
	return u.String(), user, pass, nil
}

// Host returns host:port of an address made by ParseAddress.
func Host(address string) string {
	u, err := url.Parse(address)
	if err != nil {
		return ""
	}
	if u.Port() != "" {
		return u.Host
	}
	port := "554"
	if u.Scheme == "rtsps" {
		port = "322"
	}
	return net.JoinHostPort(u.Hostname(), port)
}

func withLogin(address, user, pass string) string {
	u, err := url.Parse(address)
	if err != nil {
		return address
	}
	if user != "" || pass != "" {
		u.User = url.UserPassword(user, pass)
	}
	// url leaves $ and a few others alone in a login; go2rtc reads ${...}.
	return strings.ReplaceAll(u.String(), "$", "%24")
}

// Source is the go2rtc source for one of a camera's streams.
func Source(c store.Camera, sub bool) string {
	address, info := c.Main, c.Info
	if sub {
		address, info = c.Sub, c.SubInf
	}
	s := withLogin(address, c.User, c.Pass) + "#backchannel=0"
	if info.Silent {
		s += "#media=video"
	}
	return s
}
