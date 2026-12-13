package sshcmd

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/t1nk333r/drivetek-connect-desktop/api"
	"github.com/t1nk333r/drivetek-connect-desktop/config"
	"github.com/t1nk333r/drivetek-connect-desktop/managers"
	"github.com/t1nk333r/drivetek-connect-desktop/tunnel"
	"golang.org/x/crypto/ssh"
)

// Run runs `drivetek-connect ssh` with the arguments after "ssh" and returns
// the exit status: ssh(1)'s, or 1 when the session couldn't start.
func Run(args []string) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprint(os.Stderr, Usage)
		if len(args) == 0 {
			return 2
		}
		return 0
	}
	target, err := ParseTarget(args[0])
	if err != nil {
		fmt.Fprintf(os.Stderr, "drivetek-connect ssh: %v\n\n%s", err, Usage)
		return 2
	}
	code, err := run(target, ParsePassthrough(args[1:]))
	if err != nil {
		fmt.Fprintf(os.Stderr, "drivetek-connect ssh: %v\n", err)
		return 1
	}
	return code
}

func run(target Target, pass Passthrough) (int, error) {
	status, err := tunnel.ReadOLMStatus()
	if err != nil {
		return 1, errors.New("Drivetek Connect isn't connected; connect it first")
	}

	account, err := activeAccount()
	if err != nil {
		return 1, err
	}
	orgID := account.OrgID
	if orgID == "" {
		orgID = status.OrgID
	}
	if orgID == "" {
		return 1, errors.New("no organization is selected in Drivetek Connect")
	}

	secrets, err := managers.LoadOwnSecrets(account.UserID)
	if errors.Is(err, managers.ErrNoSavedSession) || (err == nil && secrets.SessionToken == "") {
		return 1, errors.New("Drivetek Connect has no saved sign-in; sign in in the app first")
	}
	if err != nil {
		return 1, err
	}
	client := api.NewAPIClient(account.Hostname, secrets.SessionToken)
	client.SetSessionCookieName(config.NewConfigManager().GetSessionCookieName())

	// Connect the resource's site now if the tunnel connects sites on demand.
	// Older OLMs don't have this, and then the site is already connected.
	_ = tunnel.JITConnectResource(target.Resource)

	privatePEM, signed, err := signKey(client, orgID, target)
	if err != nil {
		return 1, err
	}
	if signed.Hostname == "" {
		return 1, errors.New("the server didn't say which host to connect to")
	}
	if err := waitForSite(siteIDs(signed)); err != nil {
		return 1, err
	}

	session := Session{User: signed.User, Alias: target.Resource, Hostname: signed.Hostname}
	if signed.Certificate == "" {
		// Manual authentication (for example PAM): no certificate, so the
		// signed key is no use. ssh(1) uses the user's own keys and agent.
		fmt.Fprintln(os.Stderr, "No certificate was issued for this resource; ssh will use your own keys or a password.")
		return runSSH(session, pass)
	}

	dir, err := os.MkdirTemp("", "drivetek-connect-ssh-")
	if err != nil {
		return 1, err
	}
	defer os.RemoveAll(dir)
	session.KeyPath = filepath.Join(dir, "id_ed25519")
	session.CertPath = session.KeyPath + "-cert.pub"
	if err := os.WriteFile(session.KeyPath, privatePEM, 0o600); err != nil {
		return 1, err
	}
	if err := os.WriteFile(session.CertPath, []byte(signed.Certificate), 0o600); err != nil {
		return 1, err
	}
	return runSSH(session, pass)
}

// activeAccount reads the account the app is signed in as, without creating
// or rewriting anything in the app's data directory.
func activeAccount() (*config.Account, error) {
	data, err := os.ReadFile(filepath.Join(config.UserDataDir(), config.AccountsFileName))
	if err != nil {
		return nil, errors.New("Drivetek Connect isn't signed in on this account; sign in in the app first")
	}
	var accounts config.AccountManager
	if err := json.Unmarshal(data, &accounts); err != nil {
		return nil, fmt.Errorf("read the app's accounts: %w", err)
	}
	account, err := accounts.ActiveAccount()
	if err != nil {
		return nil, errors.New("Drivetek Connect isn't signed in; sign in in the app first")
	}
	return account, nil
}

// Polling for the server to push a signed key to the site: 250 ms, then
// doubling, about 16 s in all, as the Pangolin CLI does.
const (
	pushPollFirst = 250 * time.Millisecond
	pushPollSteps = 6
)

// signKey makes an Ed25519 key pair and has the server sign it for the
// resource. It returns the private key in OpenSSH PEM form.
func signKey(client *api.APIClient, orgID string, target Target) ([]byte, *api.SignSSHKeyResponse, error) {
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, nil, fmt.Errorf("make a key: %w", err)
	}
	block, err := ssh.MarshalPrivateKey(private, "drivetek-connect")
	if err != nil {
		return nil, nil, fmt.Errorf("encode the key: %w", err)
	}
	sshPublic, err := ssh.NewPublicKey(public)
	if err != nil {
		return nil, nil, fmt.Errorf("encode the key: %w", err)
	}

	signed, err := client.SignSSHKey(orgID, api.SignSSHKeyRequest{
		PublicKey: strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPublic))),
		Resource:  target.Resource,
		Username:  target.Username,
	})
	if err != nil {
		var apiErr *api.APIError
		if errors.As(err, &apiErr) && apiErr.RequiresReauthentication() {
			return nil, nil, errors.New("the app's session has expired; sign in again in Drivetek Connect")
		}
		return nil, nil, fmt.Errorf("SSH: %w", err)
	}

	messages := signed.MessageIDs
	if len(messages) == 0 && signed.MessageID != 0 {
		messages = []int64{signed.MessageID}
	}
	if len(messages) > 0 {
		if err := waitForKeyPush(client, messages); err != nil {
			return nil, nil, err
		}
	}
	return pem.EncodeToMemory(block), signed, nil
}

// waitForKeyPush waits until the server reports that one of the sites has
// the signed key.
func waitForKeyPush(client *api.APIClient, messages []int64) error {
	interval := pushPollFirst
	time.Sleep(interval)
	for step := 0; step <= pushPollSteps; step++ {
		for _, id := range messages {
			msg, err := client.GetRoundTripMessage(id)
			if err != nil {
				return fmt.Errorf("SSH: %w", err)
			}
			if msg.Complete {
				if msg.Error != nil && *msg.Error != "" {
					return fmt.Errorf("SSH: %s", *msg.Error)
				}
				return nil
			}
		}
		if step < pushPollSteps {
			time.Sleep(interval)
			interval *= 2
		}
	}
	return errors.New("SSH: timed out waiting for the site to accept the key")
}

func siteIDs(signed *api.SignSSHKeyResponse) []int {
	var ids []int
	if signed.SiteID != 0 {
		ids = append(ids, signed.SiteID)
	}
	for _, id := range signed.SiteIDs {
		if id != 0 {
			ids = append(ids, id)
		}
	}
	return ids
}

const (
	siteAppearTimeout  = 15 * time.Second
	siteConnectTimeout = 30 * time.Second
	sitePollInterval   = 500 * time.Millisecond
)

// waitForSite waits until the tunnel has one of the sites as a peer and it
// is connected. Servers that don't name the sites skip the wait.
func waitForSite(ids []int) error {
	if len(ids) == 0 {
		return nil
	}
	appearDeadline := time.Now().Add(siteAppearTimeout)
	var connectDeadline time.Time
	said := false
	for {
		appeared, connected := false, false
		if status, err := tunnel.ReadOLMStatus(); err == nil {
			for _, id := range ids {
				if peer, ok := status.PeerStatuses[id]; ok && peer != nil {
					appeared = true
					connected = connected || peer.Connected
				}
			}
		}
		now := time.Now()
		switch {
		case connected:
			return nil
		case !appeared && connectDeadline.IsZero() && now.After(appearDeadline):
			return errors.New("the tunnel didn't add the resource's site; try disconnecting and connecting again")
		case appeared && connectDeadline.IsZero():
			connectDeadline = now.Add(siteConnectTimeout)
		case !connectDeadline.IsZero() && now.After(connectDeadline):
			return errors.New("timed out waiting for the resource's site to connect")
		}
		if appeared && !said {
			fmt.Fprintln(os.Stderr, "Connecting to the site…")
			said = true
		}
		time.Sleep(sitePollInterval)
	}
}

// runSSH runs ssh(1) on this terminal and returns its exit status.
func runSSH(session Session, pass Passthrough) (int, error) {
	path, err := exec.LookPath("ssh")
	if err != nil {
		return 1, errors.New("ssh isn't installed (install OpenSSH's client)")
	}
	cmd := exec.Command(path, BuildArgs(session, pass)...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr

	// ssh gets Ctrl+C from the terminal itself. Catch it here only so this
	// process stays alive to delete the key when ssh exits; pass on
	// signals sent to this process alone.
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(signals)

	if err := cmd.Start(); err != nil {
		return 1, err
	}
	go func() {
		for sig := range signals {
			if sig != syscall.SIGINT {
				_ = cmd.Process.Signal(sig)
			}
		}
	}()
	err = cmd.Wait()
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		if exitErr.ExitCode() >= 0 {
			return exitErr.ExitCode(), nil
		}
		return 255, nil // killed by a signal
	}
	if err != nil {
		return 1, err
	}
	return 0, nil
}
