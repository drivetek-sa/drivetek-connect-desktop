package ui

import (
	"testing"

	"github.com/t1nk333r/drivetek-connect-desktop/api"
)

func TestDropBaseFromResource(t *testing.T) {
	str := func(s string) *string { return &s }
	cases := []struct {
		name string
		r    api.LauncherResource
		want string
	}{
		{"private http resource", api.LauncherResource{ResourceType: "site", Name: "drop", Enabled: true, Mode: "http",
			AccessURL: str("https://drop.edge.example.com/")}, "https://drop.edge.example.com"},
		{"name in another case", api.LauncherResource{ResourceType: "site", Name: " Drop ", Enabled: true, Mode: "http",
			AccessURL: str("https://drop.example.com")}, "https://drop.example.com"},
		{"older server: domain only", api.LauncherResource{ResourceType: "site", Name: "drop", Enabled: true, Mode: "http",
			AccessCopyValue: "drop.example.com"}, "https://drop.example.com"},
		{"public resource", api.LauncherResource{ResourceType: "public", Name: "drop", Enabled: true, Mode: "http",
			AccessURL: str("https://drop.example.com")}, ""},
		{"disabled", api.LauncherResource{ResourceType: "site", Name: "drop", Mode: "http",
			AccessURL: str("https://drop.example.com")}, ""},
		{"another name", api.LauncherResource{ResourceType: "site", Name: "dropbox", Enabled: true, Mode: "http",
			AccessURL: str("https://dropbox.example.com")}, ""},
		{"not a web address", api.LauncherResource{ResourceType: "site", Name: "drop", Enabled: true, Mode: "host",
			AccessCopyValue: "10.0.0.5"}, ""},
	}
	for _, c := range cases {
		if got := dropBaseFromResource(c.r); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

func TestDropMenuSection(t *testing.T) {
	in := menuInputs{
		Authenticated:   true,
		Accounts:        []menuAccount{{UserID: "u"}},
		ActiveAccountID: "u",
		CurrentOrgID:    "o",
		TunnelPhase:     phaseRunning,
	}
	find := func(items []MenuItem, id string) *MenuItem {
		for i := range items {
			if items[i].ID == id {
				return &items[i]
			}
		}
		return nil
	}

	if find(buildMenuState(in).Items, menuIDDropOpen) != nil {
		t.Fatal("Drop shown without a drop server")
	}

	in.DropAvailable = true
	in.DropInboxes = []string{"iphone", "s24"}
	items := buildMenuState(in).Items
	send := find(items, "drop.send")
	if send == nil || find(items, menuIDDropOpen) == nil {
		t.Fatalf("Drop section missing: %+v", items)
	}
	if send.Label != "Send File To" || find(send.Items, menuPrefixDropSend+"s24") == nil {
		t.Fatalf("send submenu: %+v", send)
	}

	in.DropInboxes = nil
	in.DropSending = true
	send = find(buildMenuState(in).Items, "drop.send")
	if send.Label != "Sending…" || len(send.Items) != 2 || send.Items[1].Kind != MenuKindLabel {
		t.Fatalf("no other devices, sending: %+v", send)
	}

	in.SessionExpired = true
	if find(buildMenuState(in).Items, menuIDDropOpen) != nil {
		t.Fatal("Drop shown with an expired session")
	}
}
