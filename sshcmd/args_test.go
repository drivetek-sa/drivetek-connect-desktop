package sshcmd

import (
	"reflect"
	"testing"
)

func TestParseTarget(t *testing.T) {
	for _, tc := range []struct {
		arg     string
		want    Target
		wantErr bool
	}{
		{"db", Target{Resource: "db"}, false},
		{"root@db.internal", Target{Username: "root", Resource: "db.internal"}, false},
		{"@db", Target{Resource: "db"}, false},
		{"root@", Target{}, true},
		{"", Target{}, true},
		{"-L", Target{}, true},
	} {
		got, err := ParseTarget(tc.arg)
		if (err != nil) != tc.wantErr || got != tc.want {
			t.Errorf("ParseTarget(%q) = %+v, %v; want %+v, error %v", tc.arg, got, err, tc.want, tc.wantErr)
		}
	}
}

func TestParsePassthrough(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want Passthrough
	}{
		{"nothing", nil, Passthrough{}},
		{"forward", []string{"-L", "8080:127.0.0.1:80", "-N"}, Passthrough{Options: []string{"-L", "8080:127.0.0.1:80", "-N"}}},
		{"joined value", []string{"-L8080:127.0.0.1:80", "uptime"}, Passthrough{Options: []string{"-L8080:127.0.0.1:80"}, RemoteCommand: []string{"uptime"}}},
		{"grouped flags", []string{"-NL", "8080:h:80", "-v"}, Passthrough{Options: []string{"-NL", "8080:h:80", "-v"}}},
		{"command", []string{"ls", "-la", "/"}, Passthrough{RemoteCommand: []string{"ls", "-la", "/"}}},
		{"port then command", []string{"-p", "2222", "-t", "top"}, Passthrough{Options: []string{"-p", "2222", "-t"}, RemoteCommand: []string{"top"}}},
		{"double dash", []string{"-v", "--", "-x"}, Passthrough{Options: []string{"-v", "--"}, RemoteCommand: []string{"-x"}}},
		{"value missing", []string{"-o"}, Passthrough{Options: []string{"-o"}}},
	} {
		if got := ParsePassthrough(tc.args); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: got %+v, want %+v", tc.name, got, tc.want)
		}
	}
}

func TestBuildArgs(t *testing.T) {
	common := []string{
		"-o", "PubkeyAuthentication=yes",
		"-o", "PreferredAuthentications=publickey,keyboard-interactive,password",
	}
	hosts := []string{"-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile=/dev/null", "-o", "LogLevel=ERROR"}
	join := func(parts ...[]string) []string {
		var out []string
		for _, p := range parts {
			out = append(out, p...)
		}
		return out
	}

	got := BuildArgs(
		Session{User: "root", Alias: "db.internal", Hostname: "100.96.0.5", KeyPath: "/k", CertPath: "/k-cert.pub"},
		Passthrough{Options: []string{"-N"}, RemoteCommand: []string{"uptime"}},
	)
	want := join(
		[]string{"-l", "root", "-o", "HostName=100.96.0.5", "-i", "/k", "-o", "CertificateFile=/k-cert.pub"},
		common, []string{"-o", "IdentitiesOnly=yes"}, hosts,
		[]string{"-N", "db.internal", "uptime"},
	)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("signed key:\n got %q\nwant %q", got, want)
	}

	// Manual authentication: no key, the host as the destination.
	got = BuildArgs(Session{Alias: "db", Hostname: "db"}, Passthrough{})
	want = join(common, hosts, []string{"db"})
	if !reflect.DeepEqual(got, want) {
		t.Errorf("manual auth:\n got %q\nwant %q", got, want)
	}
}
