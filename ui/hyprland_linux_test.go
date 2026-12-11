package ui

import (
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/wailsapp/wails/v3/pkg/application"
)

func xmon(name string, x, y, w, h int) monitor {
	return monitor{Name: name, Bounds: application.Rect{X: x, Y: y, Width: w, Height: h}}
}

func TestHyprlandToX(t *testing.T) {
	// Measured: one 2560x1440 screen that Hyprland puts at 0,1080 (a second
	// output is inactive) and XWayland at 0,0, with a 26 px bar at the bottom.
	single := []hyprMonitor{{Name: "DP-1", X: 0, Y: 1080, Width: 2560, Height: 1440, Scale: 1, Reserved: []int{0, 0, 0, 26}}}
	singleX := []monitor{xmon("DP-1", 0, 0, 2560, 1440)}

	// Two screens whose X order differs from Hyprland's.
	two := []hyprMonitor{
		{Name: "HDMI-A-1", X: 0, Y: 0, Width: 1920, Height: 1080, Scale: 1},
		{Name: "DP-1", X: 0, Y: 1080, Width: 2560, Height: 1440, Scale: 1},
	}
	twoX := []monitor{xmon("DP-1", 0, 0, 2560, 1440), xmon("HDMI-A-1", 2560, 0, 1920, 1080)}

	// 4K at 1.5 with xwayland:force_zero_scaling: X is in physical pixels.
	scaled := []hyprMonitor{{Name: "DP-1", Width: 3840, Height: 2160, Scale: 1.5, Reserved: []int{0, 30, 0, 0}}}
	scaledX := []monitor{xmon("DP-1", 0, 0, 3840, 2160)}
	// The same without force_zero_scaling: X is in logical pixels.
	scaledLogicalX := []monitor{xmon("DP-1", 0, 0, 2560, 1440)}

	// A portrait screen: transform 1 swaps the mode's width and height.
	portrait := []hyprMonitor{{Name: "DP-2", X: 100, Width: 2560, Height: 1440, Scale: 1, Transform: 1}}
	portraitX := []monitor{xmon("DP-2", 0, 0, 1440, 2560)}

	tests := []struct {
		name   string
		hm     []hyprMonitor
		xm     []monitor
		cx, cy float64
		x, y   int
		ok     bool
	}{
		{"on the bottom bar: held just above it", single, singleX, 2400, 2507, 2400, 1413, true},
		{"mid-screen", single, singleX, 879, 2004, 879, 924, true},
		{"matched by name, not order", two, twoX, 100, 1200, 100, 120, true},
		{"the other screen", two, twoX, 1900, 50, 4460, 50, true},
		{"force_zero_scaling, top bar", scaled, scaledX, 1000, 5, 1500, 45, true},
		{"logical X", scaled, scaledLogicalX, 1000, 500, 1000, 500, true},
		{"portrait", portrait, portraitX, 1000, 2000, 900, 2000, true},
		{"one each, GDK has no name", single, []monitor{xmon("", 0, 0, 2560, 1440)}, 10, 1090, 10, 10, true},
		{"no X monitor of that name", two, []monitor{xmon("DP-3", 0, 0, 2560, 1440)}, 100, 1200, 0, 0, false},
		{"off every screen", single, singleX, 5000, 10, 0, 0, false},
		{"no monitors", nil, singleX, 10, 10, 0, 0, false},
	}
	for _, tt := range tests {
		x, y, ok := hyprlandToX(tt.cx, tt.cy, tt.hm, tt.xm)
		if ok != tt.ok || x != tt.x || y != tt.y {
			t.Errorf("%s: got %d,%d %v, want %d,%d %v", tt.name, x, y, ok, tt.x, tt.y, tt.ok)
		}
	}
}

func TestHyprlandMonitorJSON(t *testing.T) {
	// The fields used, as Hyprland 0.57 sends them.
	var mons []hyprMonitor
	in := `[{"id":0,"name":"DP-1","x":0,"y":1080,"width":2560,"height":1440,"scale":1.00,"transform":0,"reserved":[0,0,0,26],"focused":true}]`
	if err := json.Unmarshal([]byte(in), &mons); err != nil {
		t.Fatal(err)
	}
	want := hyprMonitor{Name: "DP-1", Y: 1080, Width: 2560, Height: 1440, Scale: 1, Reserved: []int{0, 0, 0, 26}}
	got := mons[0]
	if got.Name != want.Name || got.Y != want.Y || got.Width != want.Width || got.Scale != want.Scale || len(got.Reserved) != 4 || got.Reserved[3] != 26 {
		t.Errorf("got %+v", got)
	}
}

func TestHyprlandQuery(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", dir)
	t.Setenv("HYPRLAND_INSTANCE_SIGNATURE", "sig")
	sock := filepath.Join(dir, "hypr", "sig", ".socket.sock")
	if err := os.MkdirAll(filepath.Dir(sock), 0o700); err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			buf := make([]byte, 64)
			n, _ := c.Read(buf)
			if string(buf[:n]) == "j/cursorpos" {
				_, _ = c.Write([]byte(`{"x": 879, "y": 2004}`))
			}
			c.Close()
		}
	}()

	if got := hyprlandSocket(); got != sock {
		t.Fatalf("socket %q, want %q", got, sock)
	}
	var cur hyprCursor
	if err := hyprlandQuery(sock, "cursorpos", &cur); err != nil || cur.X != 879 || cur.Y != 2004 {
		t.Errorf("cursorpos: %+v %v", cur, err)
	}
	var mons []hyprMonitor
	if err := hyprlandQuery(sock, "monitors", &mons); err == nil {
		t.Error("an empty reply should be an error")
	}

	t.Setenv("HYPRLAND_INSTANCE_SIGNATURE", "../sig")
	if got := hyprlandSocket(); got != "" {
		t.Errorf("a signature with a path in it: %q", got)
	}
	t.Setenv("HYPRLAND_INSTANCE_SIGNATURE", "")
	if got := hyprlandSocket(); got != "" {
		t.Errorf("outside Hyprland: %q", got)
	}
}
