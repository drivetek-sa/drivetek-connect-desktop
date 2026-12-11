package ui

import (
	"encoding/json"
	"errors"
	"io"
	"math"
	"net"
	"os"
	"path/filepath"
	"time"

	"github.com/fosrl/newt/logger"
)

// Tray hosts built on Quickshell (haseen, Omarchy's shell and others) send
// Activate(0, 0): a Wayland bar does not know where its icon is on screen. The
// fallback, the X pointer, is stale under XWayland unless the pointer was last
// over an X window, so on Hyprland the popup opened wherever that had been,
// often mid-screen. Hyprland knows the pointer, so ask it.
//
// Hyprland's layout and XWayland's screen are different coordinate spaces: it
// lays XWayland's monitors out itself (one screen at 0,1080 in Hyprland's
// layout was at 0,0 in X), and with xwayland:force_zero_scaling X is in
// physical pixels. So the pointer is mapped through the monitor it is on,
// matched by output name, which XWayland takes from the compositor.

// hyprMonitor is one entry of Hyprland's `j/monitors`. Position and reserved
// edges are logical pixels; Width and Height are the mode in physical pixels.
type hyprMonitor struct {
	Name      string  `json:"name"`
	X         int     `json:"x"`
	Y         int     `json:"y"`
	Width     int     `json:"width"`
	Height    int     `json:"height"`
	Scale     float64 `json:"scale"`
	Transform int     `json:"transform"`
	Reserved  []int   `json:"reserved"` // left, top, right, bottom
}

type hyprCursor struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
}

// hyprlandPointer returns the pointer in GTK units on the X screen, when the
// session is Hyprland.
func hyprlandPointer() (int, int, bool) {
	sock := hyprlandSocket()
	if sock == "" {
		return 0, 0, false
	}
	var cur hyprCursor
	var mons []hyprMonitor
	if err := hyprlandQuery(sock, "cursorpos", &cur); err != nil {
		logger.Debug("Tray: Hyprland cursor: %v", err)
		return 0, 0, false
	}
	if err := hyprlandQuery(sock, "monitors", &mons); err != nil {
		logger.Debug("Tray: Hyprland monitors: %v", err)
		return 0, 0, false
	}
	x, y, ok := hyprlandToX(cur.X, cur.Y, mons, monitors())
	logger.Debug("Tray: Hyprland pointer %.0f,%.0f is %d,%d in X (%v)", cur.X, cur.Y, x, y, ok)
	return x, y, ok
}

// hyprlandSocket is Hyprland's request socket, or "" outside Hyprland.
func hyprlandSocket() string {
	sig := os.Getenv("HYPRLAND_INSTANCE_SIGNATURE")
	if sig == "" || filepath.Base(sig) != sig {
		return ""
	}
	dirs := []string{"/tmp/hypr"} // before Hyprland 0.40
	if rt := os.Getenv("XDG_RUNTIME_DIR"); rt != "" {
		dirs = append([]string{filepath.Join(rt, "hypr")}, dirs...)
	}
	for _, d := range dirs {
		p := filepath.Join(d, sig, ".socket.sock")
		if fi, err := os.Stat(p); err == nil && fi.Mode()&os.ModeSocket != 0 {
			return p
		}
	}
	return ""
}

// hyprlandQuery sends `j/<cmd>` and decodes the JSON reply. Hyprland closes
// the connection after answering.
func hyprlandQuery(sock, cmd string, v any) error {
	c, err := net.DialTimeout("unix", sock, 500*time.Millisecond)
	if err != nil {
		return err
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(time.Second))
	if _, err := c.Write([]byte("j/" + cmd)); err != nil {
		return err
	}
	b, err := io.ReadAll(io.LimitReader(c, 1<<20))
	if err != nil {
		return err
	}
	if len(b) == 0 {
		return errors.New("empty reply")
	}
	return json.Unmarshal(b, v)
}

// hyprlandToX maps a pointer at (cx, cy) in Hyprland's layout to GTK units on
// the X screen. The point is first kept off the monitor's reserved edges, so
// a click on a bar opens the popup against the bar instead of over it. ok is
// false when the pointer is on no monitor or its monitor has no X match.
func hyprlandToX(cx, cy float64, hmons []hyprMonitor, xmons []monitor) (x, y int, ok bool) {
	for _, hm := range hmons {
		if hm.Scale <= 0 || hm.Width <= 0 || hm.Height <= 0 {
			continue
		}
		w, h := float64(hm.Width)/hm.Scale, float64(hm.Height)/hm.Scale
		if hm.Transform%2 == 1 { // 90 and 270 degrees, flipped or not
			w, h = h, w
		}
		left, top := float64(hm.X), float64(hm.Y)
		if cx < left || cy < top || cx >= left+w || cy >= top+h {
			continue
		}

		xm, found := xMonitorFor(hm.Name, len(hmons), xmons)
		if !found {
			return 0, 0, false
		}

		var rl, rt, rr, rb float64
		if len(hm.Reserved) == 4 {
			rl, rt = float64(hm.Reserved[0]), float64(hm.Reserved[1])
			rr, rb = float64(hm.Reserved[2]), float64(hm.Reserved[3])
		}
		if rl+rr < w {
			cx = math.Min(math.Max(cx, left+rl), left+w-rr-1)
		}
		if rt+rb < h {
			cy = math.Min(math.Max(cy, top+rt), top+h-rb-1)
		}

		b := xm.Bounds
		x = b.X + int(math.Round((cx-left)*float64(b.Width)/w))
		y = b.Y + int(math.Round((cy-top)*float64(b.Height)/h))
		return min(max(x, b.X), b.X+b.Width-1), min(max(y, b.Y), b.Y+b.Height-1), true
	}
	return 0, 0, false
}

// xMonitorFor is the X monitor with Hyprland's output name, or the only one
// when both sides have a single monitor and GDK reports no name.
func xMonitorFor(name string, hyprCount int, xmons []monitor) (monitor, bool) {
	for _, m := range xmons {
		if m.Name != "" && m.Name == name {
			return m, true
		}
	}
	if hyprCount == 1 && len(xmons) == 1 && xmons[0].Name == "" {
		return xmons[0], true
	}
	return monitor{}, false
}
