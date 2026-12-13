// Package sshcmd is `drivetek-connect ssh`: an SSH session to a Pangolin SSH
// resource, signed in with the app's session. It does what the Pangolin CLI's
// `pangolin ssh` does (github.com/fosrl/cli, cmd/ssh, AGPL-3.0): sign a fresh
// key just in time, make sure the tunnel reaches the resource's site, then
// run the system OpenSSH client with that key.
package sshcmd

import (
	"errors"
	"strings"
)

// Usage is the help text for the ssh command.
const Usage = `Usage: drivetek-connect ssh [user@]<resource> [ssh options] [command]

Opens an SSH session to a Pangolin SSH resource (its alias or identifier)
through the connected Drivetek Connect tunnel, signed in as the app's account.
A key pair is made and signed for this session only. Options after the
resource go to ssh(1), for example: -L 8080:127.0.0.1:80 -N
`

var errTargetRequired = errors.New("a resource (alias or identifier) is required")

// Target is what the user asked to connect to.
type Target struct {
	Username string // before "@"; empty lets the server choose
	Resource string // alias or identifier
}

// ParseTarget splits "[user@]resource".
func ParseTarget(arg string) (Target, error) {
	if arg == "" || strings.HasPrefix(arg, "-") {
		return Target{}, errTargetRequired
	}
	user, resource, hasAt := strings.Cut(arg, "@")
	if !hasAt {
		return Target{Resource: arg}, nil
	}
	if resource == "" {
		return Target{}, errTargetRequired
	}
	return Target{Username: user, Resource: resource}, nil
}

// Passthrough is what follows the resource: ssh(1) options, which have to
// go before the destination, and then the remote command.
type Passthrough struct {
	Options       []string
	RemoteCommand []string
}

// ParsePassthrough splits the arguments after the resource into ssh(1)
// options and the remote command. The first argument that isn't an option
// or an option's value starts the command; "--" ends the options.
func ParsePassthrough(args []string) Passthrough {
	var p Passthrough
	i := 0
	for i < len(args) {
		a := args[i]
		if a == "--" {
			p.Options = append(p.Options, a)
			i++
			break
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			break
		}
		end := i + 1
		if optionTakesValue(a) && end < len(args) {
			end++
		}
		p.Options = append(p.Options, args[i:end]...)
		i = end
	}
	if i < len(args) {
		p.RemoteCommand = append([]string(nil), args[i:]...)
	}
	return p
}

// sshFlagsWithValue are the ssh(1) single-letter options that take a value.
const sshFlagsWithValue = "BbcDEeFIiJLlmOopQRSWw"

// optionTakesValue reports whether a, an ssh(1) option, is followed by its
// value as a separate argument: "-L" (value next) but not "-L8080:h:80",
// and "-NL" where the last letter is the one that takes it.
func optionTakesValue(a string) bool {
	if strings.HasPrefix(a, "--") {
		return false
	}
	flags := a[1:]
	for j := 0; j < len(flags); j++ {
		if strings.IndexByte(sshFlagsWithValue, flags[j]) >= 0 {
			// The rest of the argument, if any, is this option's value.
			return j == len(flags)-1
		}
	}
	return false
}

// Session is how to reach the resource, as the server gave it.
type Session struct {
	User     string // login name; empty leaves it to ssh(1)
	Alias    string // what the user typed, so ~/.ssh/config Host blocks match
	Hostname string // where to connect, applied with -o HostName=
	KeyPath  string // signed private key; empty for manual authentication
	CertPath string // its certificate
}

// BuildArgs returns ssh(1)'s arguments (without the program name):
// identity, the user's options, the destination, then the remote command.
func BuildArgs(s Session, p Passthrough) []string {
	var args []string
	if s.User != "" {
		args = append(args, "-l", s.User)
	}
	target := s.Hostname
	if s.Alias != "" && s.Alias != s.Hostname {
		args = append(args, "-o", "HostName="+s.Hostname)
		target = s.Alias
	}
	if s.KeyPath != "" {
		args = append(args, "-i", s.KeyPath)
	}
	if s.CertPath != "" {
		args = append(args, "-o", "CertificateFile="+s.CertPath)
	}
	args = append(args,
		"-o", "PubkeyAuthentication=yes",
		"-o", "PreferredAuthentications=publickey,keyboard-interactive,password",
	)
	if s.KeyPath != "" {
		// Offer only the signed key, not the agent's.
		args = append(args, "-o", "IdentitiesOnly=yes")
	}
	// Pangolin's built-in SSH server makes a new host key each time it
	// starts, so known_hosts would only raise false alarms.
	args = append(args,
		"-o", "StrictHostKeyChecking=no",
		"-o", "UserKnownHostsFile=/dev/null",
		"-o", "LogLevel=ERROR",
	)
	args = append(args, p.Options...)
	args = append(args, target)
	return append(args, p.RemoteCommand...)
}
