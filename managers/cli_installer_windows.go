package managers

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"
	"unsafe"

	"github.com/fosrl/newt/logger"
	"github.com/t1nk333r/drivetek-connect-desktop/updater"
	"golang.org/x/sys/windows"
)

// The Drivetek Connect CLI's installer, and where it puts drivetek-connect.exe.
const (
	cliInstallerAssetName = "drivetek-connect_windows_installer.msi"
	cliInstallDirName     = "drivetek-connect-cli"
	cliExeName            = "drivetek-connect.exe"
)

func IsCLIInstalled() bool {
	programFiles := os.Getenv("ProgramFiles")
	if programFiles != "" {
		defaultInstallPath := filepath.Join(programFiles, cliInstallDirName, cliExeName)
		if _, err := os.Stat(defaultInstallPath); err == nil {
			return true
		}
	}

	_, err := exec.LookPath(cliExeName)
	return err == nil
}

// authorizeCLIInstall returns the token the installer runs with: a copy of
// the connected user's elevated token, so only administrators can install.
// It is a copy because the service closes the original when that UI
// disconnects, which can happen during the install; InstallCLI closes it.
func authorizeCLIInstall(s *ManagerService) (userToken, error) {
	if s.elevatedToken == 0 {
		return 0, errors.New("manager is not running with elevated privileges")
	}
	held, _, err := holdUpdateToken(s.elevatedToken)
	if err != nil {
		return 0, err
	}
	return userToken(held), nil
}

// InstallCLI downloads the CLI's installer and runs it with userToken, the
// copy authorizeCLIInstall made, which it closes when done.
func InstallCLI(userToken uintptr) error {
	if userToken != 0 {
		defer windows.Token(userToken).Close()
	}
	release, err := getLatestCLIRelease()
	if err != nil {
		return err
	}

	installerURL, digest, err := release.asset(cliInstallerAssetName)
	if err != nil {
		return err
	}
	logger.Info("Installing Drivetek Connect CLI %s from %s", release.Version, installerURL)

	tempDir, err := cliInstallerTempDir()
	if err != nil {
		return fmt.Errorf("failed to create temp dir: %w", err)
	}
	defer os.RemoveAll(tempDir)

	installerPath := filepath.Join(tempDir, cliInstallerAssetName)
	if err := downloadCLIAsset(installerURL, installerPath, digest); err != nil {
		return err
	}

	if err := runCLIInstaller(installerPath, userToken); err != nil {
		return err
	}

	return nil
}

// cliInstallerTempDir creates a new, randomly named folder in the Windows
// temp folder that only SYSTEM can change and administrators (msiexec runs
// as the installing administrator) can read. os.MkdirTemp's folder would
// take its permissions from the temp folder, which users can create in, so
// the installer could be changed between the download's hash check and
// msiexec reading it. Same approach as the updater's msiTempFile.
func cliInstallerTempDir() (string, error) {
	var randBytes [16]byte
	if _, err := rand.Read(randBytes[:]); err != nil {
		return "", err
	}
	windir, err := windows.GetWindowsDirectory()
	if err != nil {
		return "", err
	}
	sd, err := windows.SecurityDescriptorFromString("O:SYD:PAI(A;OICI;FA;;;SY)(A;OICI;0x1200a9;;;BA)")
	if err != nil {
		return "", err
	}
	sa := &windows.SecurityAttributes{
		Length:             uint32(unsafe.Sizeof(windows.SecurityAttributes{})),
		SecurityDescriptor: sd,
	}
	name := filepath.Join(windir, "Temp", "drivetek-connect-cli-"+hex.EncodeToString(randBytes[:]))
	name16, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return "", err
	}
	// Fails if the name exists, so nobody can have prepared it.
	err = windows.CreateDirectory(name16, sa)
	runtime.KeepAlive(sd)
	if err != nil {
		return "", err
	}
	return name, nil
}

func runCLIInstaller(installerPath string, userToken uintptr) error {
	// msiexec by its full path in System32, never found through PATH or
	// WINDIR, which come from the environment.
	system32, err := windows.GetSystemDirectory()
	if err != nil {
		return fmt.Errorf("finding the System32 folder: %w", err)
	}
	msiExecPath := filepath.Join(system32, "msiexec.exe")

	devNull, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		return fmt.Errorf("failed to open null device: %w", err)
	}
	defer devNull.Close()

	// An environment the administrator's own registry can't change (see
	// updater.MsiexecEnv). TEMP is the system temp folder, as for SYSTEM:
	// the installer's own folder is read-only to administrators, and
	// msiexec, which runs as the administrator, may need to write there.
	windir, err := windows.GetSystemWindowsDirectory()
	if err != nil {
		return fmt.Errorf("finding the Windows folder: %w", err)
	}
	env, err := updater.MsiexecEnv(filepath.Join(windir, "Temp"))
	if err != nil {
		return err
	}
	attr := &os.ProcAttr{
		Sys: &syscall.SysProcAttr{
			Token: syscall.Token(userToken),
		},
		Env:   env,
		Files: []*os.File{devNull, devNull, devNull},
		Dir:   filepath.Dir(installerPath),
	}

	proc, err := os.StartProcess(msiExecPath, []string{msiExecPath, "/i", filepath.Base(installerPath)}, attr)
	if err != nil {
		return fmt.Errorf("failed to start msiexec: %w", err)
	}

	state, err := proc.Wait()
	if err != nil {
		return fmt.Errorf("failed waiting for msiexec: %w", err)
	}
	if !state.Success() {
		return &exec.ExitError{ProcessState: state}
	}

	return nil
}
