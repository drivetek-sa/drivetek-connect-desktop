@echo off
REM Build MSI installer for Drivetek Connect
REM This script creates the MSI installer from an already-built executable
REM (make build-windows VERSION=X.Y.Z).
REM Usage: scripts\build-msi.bat X.Y.Z
REM The MSI ProductVersion must be numeric, so any -suffix (e.g. -rc.1) is
REM dropped from the installer version; the file name keeps the full version.

setlocal
cd /d "%~dp0"

if "%~1"=="" (
    echo Usage: %~nx0 ^<version^> 1>&2
    exit /b 1
)
set "VERSION=%~1"
for /f "tokens=1 delims=-" %%v in ("%VERSION%") do set "MSIVERSION=%%v"

REM The MSI bundles the WebView2 Evergreen bootstrapper (about 2 MB) and runs it
REM when the WebView2 Runtime is missing. Download it once if it is not present.
set "DOWNLOADED="
if not exist ..\dll\MicrosoftEdgeWebview2Setup.exe (
    echo Downloading WebView2 bootstrapper...
    curl.exe -fL -o ..\dll\MicrosoftEdgeWebview2Setup.exe https://go.microsoft.com/fwlink/p/?LinkId=2124703 || exit /b 1
    set "DOWNLOADED=1"
)

REM Check the bootstrapper's Authenticode signature, as the release workflow
REM does: it must be valid and signed by Microsoft, or the build stops. This
REM also checks a copy that was already there.
powershell.exe -NoProfile -NonInteractive -ExecutionPolicy Bypass -Command "$sig = Get-AuthenticodeSignature -FilePath '..\dll\MicrosoftEdgeWebview2Setup.exe'; if ($sig.Status -ne 'Valid' -or $sig.SignerCertificate.Subject -notmatch 'O=Microsoft Corporation') { Write-Error ('WebView2 bootstrapper signature check failed: ' + $sig.Status + ' ' + $sig.SignerCertificate.Subject); exit 1 }"
if errorlevel 1 (
    echo The WebView2 bootstrapper in dll\ is not validly signed by Microsoft; not building the MSI. 1>&2
    if defined DOWNLOADED del ..\dll\MicrosoftEdgeWebview2Setup.exe
    exit /b 1
)

wix.exe build -arch x64 -ext WixToolset.Util.wixext -define Version=%MSIVERSION% -define BuildDir=..\build -define ProjectDir=.. -o ..\build\drivetek-connect-amd64-%VERSION%.msi ..\drivetek-connect.wxs
