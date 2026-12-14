<#
.SYNOPSIS
Checks the unsigned MSI from the windows-msi job before windows-sign-msi signs
it (.github/workflows/drivetek-release.yml).

.DESCRIPTION
windows-msi runs WiX and what it downloads with no secrets, so the release
treats its MSI as untrusted. This script opens the MSI read-only through the
Windows Installer API (msi.dll, MsiOpenDatabase with MSIDBOPEN_READONLY; it
never runs msiexec or the package) and fails unless:

- its tables are only the ones WiX builds from drivetek-connect.wxs (no
  SelfReg, Environment, LockPermissions, embedded UI and the like), and it
  holds no sub-storages (no embedded transforms);
- the CustomAction table is exactly what the .wxs at the tag declares:
  every CustomAction (type, binary, entry point or command line) and every
  SetProperty (type 51, property, value);
- the Binary table holds only the WebView2 bootstrapper, signed by
  Microsoft, and WiX's util custom action DLL with the pinned SHA-256;
- the one embedded cabinet holds exactly the File table's files: the
  DrivetekConnect.exe that windows-sign-exe signed (its SHA-256),
  wintun.dll with its pinned SHA-256, and the icons byte for byte as in the
  repository at the tag, each under its .wxs name;
- components, directories, the service, shortcuts and registry values are
  where and what the .wxs says (the service runs the exe from Program Files
  as LocalSystem with the .wxs arguments, and MsiLockPermissionsEx holds
  only the service DACLs the .wxs sets; registry values only under
  HKCU\Software\Drivetek\), and no property or AppSearch redirects a
  directory.

The expected custom actions, files, components and directories are read from
the .wxs, so changing drivetek-connect.wxs needs no change here unless it uses
something this script does not know yet, which fails with a message saying
so. Table names allowed and the pinned hashes are below and in the workflow.

.EXAMPLE
./scripts/verify-msi.ps1 -Msi build/drivetek-connect-amd64-1.7.msi -Wxs drivetek-connect.wxs -ProjectDir . -ExeSha256 <hex> -WintunDllSha256 <hex> -WixUtilCaSha256 <hex>
#>
[CmdletBinding()]
param(
    [Parameter(Mandatory)] [string] $Msi,
    [Parameter(Mandatory)] [string] $Wxs,
    [Parameter(Mandatory)] [string] $ProjectDir,
    [Parameter(Mandatory)] [ValidatePattern('^[0-9a-f]{64}$')] [string] $ExeSha256,
    [Parameter(Mandatory)] [ValidatePattern('^[0-9a-f]{64}$')] [string] $WintunDllSha256,
    [Parameter(Mandatory)] [ValidatePattern('^[0-9a-f]{64}$')] [string] $WixUtilCaSha256
)

Set-StrictMode -Version 3
$ErrorActionPreference = 'Stop'

# Tables a build of drivetek-connect.wxs has (WiX 5). Anything else fails: add
# a table here only after checking what it can make the installer do.
$AllowedTables = @(
    'AdminExecuteSequence', 'AdminUISequence', 'AdvtExecuteSequence', 'AppSearch',
    'Binary', 'Component', 'CustomAction', 'Directory', 'Feature', 'FeatureComponents',
    'File', 'Icon', 'InstallExecuteSequence', 'InstallUISequence', 'LaunchCondition',
    'Media', 'MsiFileHash', 'MsiLockPermissionsEx', 'Property', 'RegLocator', 'Registry', 'RemoveFile',
    'ServiceControl', 'ServiceInstall', 'Shortcut', 'Signature', 'Upgrade',
    '_Columns', '_Tables', '_Validation'
)
$WixUtilCa = 'Wix4UtilCA_X64'
$NameRe = '^[A-Za-z0-9_.]+$'

function Fail([string] $Message) { throw "verify-msi: $Message" }

if (-not ('DrivetekMsiReader' -as [type])) {
    Add-Type -TypeDefinition @'
using System;
using System.Collections.Generic;
using System.IO;
using System.Runtime.InteropServices;
using System.Text;

// Read-only queries on an MSI database through msi.dll.
public static class DrivetekMsiReader {
    const uint ERROR_SUCCESS = 0, ERROR_MORE_DATA = 234, ERROR_NO_MORE_ITEMS = 259;

    [DllImport("msi.dll", CharSet = CharSet.Unicode, ExactSpelling = true)]
    static extern uint MsiOpenDatabaseW(string path, IntPtr persist, out IntPtr db);
    [DllImport("msi.dll", CharSet = CharSet.Unicode, ExactSpelling = true)]
    static extern uint MsiDatabaseOpenViewW(IntPtr db, string query, out IntPtr view);
    [DllImport("msi.dll", ExactSpelling = true)]
    static extern uint MsiViewExecute(IntPtr view, IntPtr record);
    [DllImport("msi.dll", ExactSpelling = true)]
    static extern uint MsiViewFetch(IntPtr view, out IntPtr record);
    [DllImport("msi.dll", ExactSpelling = true)]
    static extern uint MsiRecordGetFieldCount(IntPtr record);
    [DllImport("msi.dll", ExactSpelling = true)]
    static extern int MsiRecordIsNull(IntPtr record, uint field);
    [DllImport("msi.dll", CharSet = CharSet.Unicode, ExactSpelling = true)]
    static extern uint MsiRecordGetStringW(IntPtr record, uint field, StringBuilder value, ref uint size);
    [DllImport("msi.dll", ExactSpelling = true)]
    static extern uint MsiRecordReadStream(IntPtr record, uint field, byte[] buffer, ref uint size);
    [DllImport("msi.dll", ExactSpelling = true)]
    static extern uint MsiCloseHandle(IntPtr handle);

    static void Check(uint rc, string what) {
        if (rc != ERROR_SUCCESS) throw new InvalidOperationException(what + " failed with error " + rc);
    }

    // MSIDBOPEN_READONLY is (LPCTSTR)0.
    public static IntPtr Open(string path) {
        IntPtr db;
        Check(MsiOpenDatabaseW(path, IntPtr.Zero, out db), "MsiOpenDatabase");
        return db;
    }

    public static void Close(IntPtr handle) {
        if (handle != IntPtr.Zero) MsiCloseHandle(handle);
    }

    static IntPtr Execute(IntPtr db, string sql) {
        IntPtr view;
        Check(MsiDatabaseOpenViewW(db, sql, out view), "MsiDatabaseOpenView(" + sql + ")");
        uint rc = MsiViewExecute(view, IntPtr.Zero);
        if (rc != ERROR_SUCCESS) {
            MsiCloseHandle(view);
            Check(rc, "MsiViewExecute(" + sql + ")");
        }
        return view;
    }

    // Every row's fields as strings (integers in decimal), null for a null field.
    public static List<string[]> Query(IntPtr db, string sql) {
        var rows = new List<string[]>();
        IntPtr view = Execute(db, sql);
        try {
            while (true) {
                IntPtr rec;
                uint rc = MsiViewFetch(view, out rec);
                if (rc == ERROR_NO_MORE_ITEMS) break;
                Check(rc, "MsiViewFetch(" + sql + ")");
                try {
                    uint n = MsiRecordGetFieldCount(rec);
                    var row = new string[n];
                    for (uint i = 1; i <= n; i++) {
                        if (MsiRecordIsNull(rec, i) != 0) continue;
                        uint size = 0;
                        var sb = new StringBuilder(1);
                        rc = MsiRecordGetStringW(rec, i, sb, ref size);
                        if (rc == ERROR_MORE_DATA) {
                            size++;
                            sb = new StringBuilder((int)size);
                            rc = MsiRecordGetStringW(rec, i, sb, ref size);
                        }
                        Check(rc, "MsiRecordGetString(" + sql + ")");
                        row[i - 1] = sb.ToString();
                    }
                    rows.Add(row);
                } finally {
                    MsiCloseHandle(rec);
                }
            }
        } finally {
            MsiCloseHandle(view);
        }
        return rows;
    }

    // The first field, a stream, of the one row the query returns.
    public static byte[] ReadStream(IntPtr db, string sql) {
        IntPtr view = Execute(db, sql);
        try {
            IntPtr rec;
            uint rc = MsiViewFetch(view, out rec);
            if (rc == ERROR_NO_MORE_ITEMS) throw new InvalidOperationException("no row for " + sql);
            Check(rc, "MsiViewFetch(" + sql + ")");
            try {
                IntPtr extra;
                rc = MsiViewFetch(view, out extra);
                if (rc == ERROR_SUCCESS) {
                    MsiCloseHandle(extra);
                    throw new InvalidOperationException("more than one row for " + sql);
                }
                if (rc != ERROR_NO_MORE_ITEMS) Check(rc, "MsiViewFetch(" + sql + ")");
                var data = new MemoryStream();
                var buffer = new byte[1 << 16];
                while (true) {
                    uint size = (uint)buffer.Length;
                    Check(MsiRecordReadStream(rec, 1, buffer, ref size), "MsiRecordReadStream(" + sql + ")");
                    if (size == 0) break;
                    data.Write(buffer, 0, (int)size);
                }
                return data.ToArray();
            } finally {
                MsiCloseHandle(rec);
            }
        } finally {
            MsiCloseHandle(view);
        }
    }
}
'@
}

function Get-BytesSha256([byte[]] $Bytes) {
    [Convert]::ToHexString([Security.Cryptography.SHA256]::HashData($Bytes)).ToLowerInvariant()
}

function Get-FileSha256([string] $Path) {
    (Get-FileHash -Algorithm SHA256 -LiteralPath $Path).Hash.ToLowerInvariant()
}

# Fails unless two lists hold the same strings, showing the difference.
function Assert-SameSet([string] $What, [string[]] $Expected, [string[]] $Actual) {
    $e = @($Expected | Sort-Object)
    $a = @($Actual | Sort-Object)
    if (($e -join "`n") -cne ($a -join "`n")) {
        $missing = @($e | Where-Object { $_ -cnotin $a })
        $extra = @($a | Where-Object { $_ -cnotin $e })
        Fail ("$What differs from drivetek-connect.wxs.`n  expected, missing: " + ($missing -join "`n    ") +
            "`n  in the MSI, unexpected: " + ($extra -join "`n    "))
    }
}

# The long name of an MSI "short|long" file or directory name.
function Get-LongName([string] $Name) {
    if ($null -eq $Name) { return '' }
    $Name.Split('|')[-1]
}

# A .wxs attribute value with the WiX variables this package uses resolved.
function Resolve-WixValue([string] $Value) {
    $v = $Value.Replace('$(sys.BUILDARCHSHORT)', 'X64')
    if ($v -match '\$\((?!var\.ProjectDir\)|var\.BuildDir\))') {
        Fail "drivetek-connect.wxs uses a WiX variable this script does not know: $Value"
    }
    $v
}

function Get-Attributes([Xml.XmlElement] $Node, [string[]] $Known) {
    $attrs = @{}
    foreach ($attr in $Node.Attributes) {
        if ($attr.LocalName -cnotin $Known) {
            Fail ("<$($Node.LocalName) Id=`"$($Node.GetAttribute('Id'))`"> in drivetek-connect.wxs uses $($attr.LocalName), " +
                'which scripts/verify-msi.ps1 does not check yet: teach it, then build the release again')
        }
        $attrs[$attr.LocalName] = $attr.Value
    }
    $attrs
}

$ns = @{ w = 'http://wixtoolset.org/schemas/v4/wxs' }
$doc = [xml](Get-Content -Raw -LiteralPath $Wxs)
function Select-Wix([string] $XPath) {
    @(Select-Xml -Xml $doc -XPath $XPath -Namespace $ns | ForEach-Object Node)
}

$work = Join-Path ([IO.Path]::GetTempPath()) ("verify-msi-" + [Guid]::NewGuid().ToString('n'))
New-Item -ItemType Directory -Path $work | Out-Null
$db = [DrivetekMsiReader]::Open((Resolve-Path -LiteralPath $Msi).Path)
try {
    # Emits one string[] per row.
    function Get-Rows([string] $Sql) { [DrivetekMsiReader]::Query($db, $Sql) }
    function Read-Stream([string] $Sql) { , [DrivetekMsiReader]::ReadStream($db, $Sql) }

    # --- Tables and sub-storages -------------------------------------------
    $tables = @((Get-Rows 'SELECT `Name` FROM `_Tables`') | ForEach-Object { $_[0] })
    $unknown = @($tables | Where-Object { $_ -cnotin $AllowedTables })
    if ($unknown.Count) { Fail "the MSI has tables drivetek-connect.wxs does not build: $($unknown -join ', ')" }
    $storages = @(Get-Rows 'SELECT `Name` FROM `_Storages`')
    if ($storages.Count) { Fail "the MSI holds sub-storages: $(($storages | ForEach-Object { $_[0] }) -join ', ')" }
    function Get-TableRows([string] $Table, [string] $Columns) {
        if ($Table -cnotin $tables) { return }
        Get-Rows "SELECT $Columns FROM ``$Table``"
    }

    # --- Custom actions ----------------------------------------------------
    $expectedActions = [Collections.Generic.List[string]]::new()
    foreach ($ca in Select-Wix '//w:CustomAction') {
        $a = Get-Attributes $ca 'Id', 'BinaryRef', 'DllEntry', 'ExeCommand', 'Execute', 'Impersonate', 'Return'
        if (-not $a['BinaryRef']) { Fail "CustomAction $($a['Id']) has no BinaryRef, which this script does not check yet" }
        if ($a['DllEntry'] -and -not $a['ExeCommand']) { $type = 1; $target = $a['DllEntry'] }
        elseif ($a['ExeCommand'] -and -not $a['DllEntry']) { $type = 2; $target = $a['ExeCommand'] }
        else { Fail "CustomAction $($a['Id']) needs exactly one of DllEntry and ExeCommand" }
        $flags = @{
            Execute     = @{ '' = 0; 'immediate' = 0; 'deferred' = 1024 }
            Impersonate = @{ '' = 0; 'yes' = 0; 'no' = 2048 }
            Return      = @{ '' = 0; 'check' = 0; 'ignore' = 64 }
        }
        foreach ($name in $flags.Keys) {
            $value = [string]$a[$name]
            if (-not $flags[$name].ContainsKey($value)) { Fail "CustomAction $($a['Id']): $name=`"$value`" is not checked yet" }
            $type += $flags[$name][$value]
        }
        $expectedActions.Add(($a['Id'], $type, (Resolve-WixValue $a['BinaryRef']), $target, '') -join "`t")
    }
    foreach ($sp in Select-Wix '//w:SetProperty') {
        $a = Get-Attributes $sp 'Id', 'Value', 'Sequence', 'Before', 'After', 'Condition'
        if ($a['Sequence'] -cne 'execute') { Fail "SetProperty $($a['Id']): only Sequence=`"execute`" is checked yet" }
        $expectedActions.Add(("Set$($a['Id'])", 51, $a['Id'], (Resolve-WixValue $a['Value']), '') -join "`t")
    }
    $actions = @(Get-TableRows 'CustomAction' '`Action`, `Type`, `Source`, `Target`, `ExtendedType`' |
        ForEach-Object { ($_ | ForEach-Object { [string]$_ }) -join "`t" })
    Assert-SameSet 'The CustomAction table' $expectedActions $actions

    # --- Binary table ------------------------------------------------------
    $wxsBinaries = @{}
    foreach ($b in Select-Wix '//w:Binary') {
        $a = Get-Attributes $b 'Id', 'SourceFile'
        $wxsBinaries[$a['Id']] = Resolve-WixValue $a['SourceFile']
    }
    $expectedBinaries = @($wxsBinaries.Keys)
    if ($expectedActions | Where-Object { $_.Split("`t")[2] -ceq $WixUtilCa }) { $expectedBinaries += $WixUtilCa }
    $binaries = @(Get-TableRows 'Binary' '`Name`' | ForEach-Object { $_[0] })
    Assert-SameSet 'The Binary table' $expectedBinaries $binaries
    foreach ($name in $binaries) {
        if ($name -notmatch $NameRe) { Fail "unexpected Binary name $name" }
        $bytes = Read-Stream "SELECT ``Data`` FROM ``Binary`` WHERE ``Name`` = '$name'"
        if ($name -ceq $WixUtilCa) {
            $hash = Get-BytesSha256 $bytes
            if ($hash -ne $WixUtilCaSha256) { Fail "Binary $name has SHA-256 $hash, not WiX's ($WixUtilCaSha256)" }
        } elseif ($wxsBinaries[$name] -like '*/dll/MicrosoftEdgeWebview2Setup.exe') {
            $path = Join-Path $work "$name.exe"
            [IO.File]::WriteAllBytes($path, $bytes)
            $sig = Get-AuthenticodeSignature -FilePath $path
            if ($sig.Status -ne 'Valid' -or $sig.SignerCertificate.Subject -notmatch 'O=Microsoft Corporation') {
                Fail "Binary $name is not signed by Microsoft: $($sig.Status) $($sig.SignerCertificate.Subject)"
            }
            # Not just any Microsoft-signed program: the Edge Update setup the
            # WebView2 bootstrapper link serves.
            $original = [Diagnostics.FileVersionInfo]::GetVersionInfo($path).OriginalFilename
            if ($original -cne 'MicrosoftEdgeUpdateSetup.exe') {
                Fail "Binary $name is $original, not the WebView2 bootstrapper (MicrosoftEdgeUpdateSetup.exe)"
            }
        } else {
            Fail "no check for Binary $name ($($wxsBinaries[$name])): teach scripts/verify-msi.ps1"
        }
        Write-Host "ok  Binary $name"
    }

    # --- Icons -------------------------------------------------------------
    $wxsIcons = @{}
    foreach ($i in Select-Wix '//w:Icon') {
        $a = Get-Attributes $i 'Id', 'SourceFile'
        $wxsIcons[$a['Id']] = Resolve-WixValue $a['SourceFile']
    }
    $icons = @(Get-TableRows 'Icon' '`Name`' | ForEach-Object { $_[0] })
    Assert-SameSet 'The Icon table' @($wxsIcons.Keys) $icons

    # Where a .wxs source file's expected content comes from.
    function Get-ExpectedSha256([string] $Source) {
        switch -CaseSensitive ($Source) {
            '$(var.BuildDir)/DrivetekConnect.exe' { return $ExeSha256 }
            '$(var.ProjectDir)/dll/wintun.dll' { return $WintunDllSha256 }
        }
        if ($Source -cmatch '^\$\(var\.ProjectDir\)/((?:icons)/[A-Za-z0-9_.-]+)$') {
            $path = Join-Path $ProjectDir $Matches[1]
            if (Test-Path -LiteralPath $path -PathType Leaf) { return Get-FileSha256 $path }
        }
        Fail "no expected content for ${Source}: teach scripts/verify-msi.ps1"
    }
    foreach ($name in $icons) {
        if ($name -notmatch $NameRe) { Fail "unexpected Icon name $name" }
        $hash = Get-BytesSha256 (Read-Stream "SELECT ``Data`` FROM ``Icon`` WHERE ``Name`` = '$name'")
        $want = Get-ExpectedSha256 $wxsIcons[$name]
        if ($hash -ne $want) { Fail "Icon $name has SHA-256 $hash, not $want" }
        Write-Host "ok  Icon $name"
    }

    # --- Directories and components ----------------------------------------
    $wxsDirs = @{ TARGETDIR = $null }
    $wxsDirNames = @{}
    foreach ($d in Select-Wix '//w:StandardDirectory') {
        $a = Get-Attributes $d 'Id'
        $wxsDirs[$a['Id']] = 'TARGETDIR'
    }
    foreach ($d in Select-Wix '//w:Directory') {
        $a = Get-Attributes $d 'Id', 'Name'
        $wxsDirs[$a['Id']] = $d.ParentNode.GetAttribute('Id')
        $wxsDirNames[$a['Id']] = $a['Name']
    }
    $dirs = @(Get-TableRows 'Directory' '`Directory`, `Directory_Parent`, `DefaultDir`')
    Assert-SameSet 'The Directory table' @($wxsDirs.Keys | ForEach-Object { "$_`t$($wxsDirs[$_])" }) `
        @($dirs | ForEach-Object { "$($_[0])`t$($_[1])" })
    foreach ($d in $dirs) {
        if ($wxsDirNames.ContainsKey($d[0]) -and (Get-LongName $d[2]) -cne $wxsDirNames[$d[0]]) {
            Fail "directory $($d[0]) is named $($d[2]), not $($wxsDirNames[$d[0]])"
        }
    }
    # Standard directories resolve from system folder properties; no property
    # or search may set any directory instead.
    $dirIds = @($wxsDirs.Keys)
    $props = @(Get-TableRows 'Property' '`Property`, `Value`')
    $setDirs = @($props | Where-Object { $_[0] -cin $dirIds } | ForEach-Object { $_[0] })
    if ($setDirs.Count) { Fail "the Property table sets directories: $($setDirs -join ', ')" }
    $allUsers = @($props | Where-Object { $_[0] -ceq 'ALLUSERS' })
    if ($allUsers.Count -ne 1 -or $allUsers[0][1] -cne '1') { Fail 'ALLUSERS is not 1 (a per-machine install)' }
    $wxsProps = @(Select-Wix '//w:Property' | ForEach-Object { $_.GetAttribute('Id') })
    $searched = @(Get-TableRows 'AppSearch' '`Property`' | ForEach-Object { $_[0] } | Where-Object { $_ -cnotin $wxsProps })
    if ($searched.Count) { Fail "AppSearch sets properties drivetek-connect.wxs does not search for: $($searched -join ', ')" }

    $wxsComponents = @{}
    $wxsKeyFiles = @{}
    foreach ($c in Select-Wix '//w:Component') {
        $wxsComponents[$c.GetAttribute('Id')] = $c.ParentNode.GetAttribute('Id')
    }
    $components = @(Get-TableRows 'Component' '`Component`, `Directory_`, `KeyPath`')
    Assert-SameSet 'The Component table' @($wxsComponents.Keys | ForEach-Object { "$_`t$($wxsComponents[$_])" }) `
        @($components | ForEach-Object { "$($_[0])`t$($_[1])" })

    # --- Files: the cabinet ------------------------------------------------
    $wxsFiles = @{}
    foreach ($f in Select-Wix '//w:File') {
        $a = Get-Attributes $f 'Id', 'Source', 'KeyPath'
        $source = Resolve-WixValue $a['Source']
        $wxsFiles[$a['Id']] = [pscustomobject]@{
            Component = $f.ParentNode.GetAttribute('Id')
            Name      = $source.Split('/')[-1]
            Sha256    = Get-ExpectedSha256 $source
        }
        if ($a['KeyPath'] -ceq 'yes') { $wxsKeyFiles[$f.ParentNode.GetAttribute('Id')] = $a['Id'] }
    }
    foreach ($c in $components) {
        if ($wxsKeyFiles.ContainsKey($c[0]) -and $c[2] -cne $wxsKeyFiles[$c[0]]) {
            Fail "component $($c[0]) has key path $($c[2]), not $($wxsKeyFiles[$c[0]])"
        }
    }
    $files = @(Get-TableRows 'File' '`File`, `Component_`, `FileName`, `Attributes`')
    Assert-SameSet 'The File table' @($wxsFiles.Keys | ForEach-Object { "$_`t$($wxsFiles[$_].Component)`t$($wxsFiles[$_].Name)" }) `
        @($files | ForEach-Object { "$($_[0])`t$($_[1])`t$(Get-LongName $_[2])" })

    # msidbFileAttributesNoncompressed would install the file from beside
    # the MSI instead of from the cabinet checked below.
    foreach ($f in $files) {
        if (([int]$f[3] -band 8192) -ne 0) { Fail "$($f[0]) is installed from outside the MSI (uncompressed)" }
    }
    $media = @(Get-TableRows 'Media' '`Cabinet`')
    if ($media.Count -ne 1 -or $media[0][0] -cnotmatch '^#([A-Za-z0-9_.]+)$') {
        Fail "expected one embedded cabinet, found: $(($media | ForEach-Object { $_[0] }) -join ', ')"
    }
    $cab = Read-Stream "SELECT ``Data`` FROM ``_Streams`` WHERE ``Name`` = '$($Matches[1])'"

    # Read the file names from the cabinet's own headers before expand.exe
    # sees it, so a crafted name can't write outside the work folder.
    if ($cab.Length -lt 36 -or [Text.Encoding]::ASCII.GetString($cab, 0, 4) -cne 'MSCF') { Fail 'the embedded cabinet is not a cabinet' }
    if ([BitConverter]::ToUInt32($cab, 8) -ne $cab.Length) { Fail 'the embedded cabinet has the wrong length' }
    if ([BitConverter]::ToUInt16($cab, 30) -ne 0) { Fail 'the embedded cabinet is spanned or has reserved fields' }
    $pos = [int][BitConverter]::ToUInt32($cab, 16)
    $cabNames = @()
    for ($i = 0; $i -lt [BitConverter]::ToUInt16($cab, 28); $i++) {
        if ($pos + 17 -gt $cab.Length) { Fail 'the embedded cabinet is truncated' }
        if (([BitConverter]::ToUInt16($cab, $pos + 14) -band 0x80) -ne 0) { Fail 'the embedded cabinet has UTF-8 file names' }
        $end = [Array]::IndexOf($cab, [byte]0, [int]($pos + 16))
        if ($end -lt 0) { Fail 'the embedded cabinet is truncated' }
        $name = [Text.Encoding]::ASCII.GetString($cab, $pos + 16, $end - $pos - 16)
        if ($name -cnotmatch $NameRe) { Fail "the embedded cabinet holds an unexpected name: $name" }
        $cabNames += $name
        $pos = $end + 1
    }
    Assert-SameSet 'The embedded cabinet' @($wxsFiles.Keys) $cabNames

    $cabPath = Join-Path $work 'files.cab'
    $out = Join-Path $work 'files'
    New-Item -ItemType Directory -Path $out | Out-Null
    [IO.File]::WriteAllBytes($cabPath, $cab)
    & (Join-Path $env:SystemRoot 'System32' 'expand.exe') $cabPath '-F:*' $out | Out-Host
    if ($LASTEXITCODE -ne 0) { Fail "expand.exe failed ($LASTEXITCODE)" }
    $expanded = @(Get-ChildItem -LiteralPath $out -Force)
    Assert-SameSet 'The expanded cabinet' @($wxsFiles.Keys) @($expanded | ForEach-Object Name)
    foreach ($item in $expanded) {
        if ($item.PSIsContainer -or $item.LinkType) { Fail "$($item.Name) in the cabinet is not a plain file" }
        $hash = Get-FileSha256 $item.FullName
        $want = $wxsFiles[$item.Name].Sha256
        if ($hash -ne $want) { Fail "$($item.Name) in the MSI has SHA-256 $hash, not $want" }
        Write-Host "ok  $hash  $($item.Name)"
    }

    # --- Service, shortcuts, registry --------------------------------------
    $wxsServices = @(Select-Wix '//w:ServiceInstall' | ForEach-Object {
            ($_.GetAttribute('Name'), $_.GetAttribute('Arguments'), $_.ParentNode.GetAttribute('Id'), '', '') -join "`t"
        })
    $services = @(Get-TableRows 'ServiceInstall' '`Name`, `Arguments`, `Component_`, `StartName`, `Password`' |
        ForEach-Object { ($_ | ForEach-Object { [string]$_ }) -join "`t" })
    Assert-SameSet 'The ServiceInstall table (name, arguments, component, account, password)' $wxsServices $services

    # MsiLockPermissionsEx sets the DACL of what it names: only the service
    # DACLs the .wxs declares, nothing on files, folders or registry keys.
    $wxsLocks = @(Select-Wix '//w:PermissionEx' | ForEach-Object {
            $a = Get-Attributes $_ 'Id', 'Sddl'
            if ($_.ParentNode.LocalName -cne 'ServiceInstall') { Fail "PermissionEx $($a['Id']) under $($_.ParentNode.LocalName) is not checked yet" }
            if (-not $a['Id']) { Fail 'a PermissionEx in drivetek-connect.wxs has no Id' }
            ($a['Id'], $_.ParentNode.GetAttribute('Id'), 'ServiceInstall', $a['Sddl'], '') -join "`t"
        })
    $locks = @(Get-TableRows 'MsiLockPermissionsEx' '`MsiLockPermissionsEx`, `LockObject`, `Table`, `SDDL`, `Condition`' |
        ForEach-Object { ($_ | ForEach-Object { [string]$_ }) -join "`t" })
    Assert-SameSet 'The MsiLockPermissionsEx table (id, object, table, SDDL, condition)' $wxsLocks $locks

    $wxsShortcuts = @(Select-Wix '//w:Shortcut' | ForEach-Object {
            ($_.GetAttribute('Id'), $_.ParentNode.ParentNode.GetAttribute('Id'), $_.GetAttribute('Target'), $_.GetAttribute('Arguments')) -join "`t"
        })
    $shortcuts = @(Get-TableRows 'Shortcut' '`Shortcut`, `Directory_`, `Target`, `Arguments`' |
        ForEach-Object { ($_ | ForEach-Object { [string]$_ }) -join "`t" })
    Assert-SameSet 'The Shortcut table' $wxsShortcuts $shortcuts

    # ServiceControl can stop or delete any service by name, RemoveFile delete
    # files in any folder a property names, and Upgrade remove other products.
    $controlEvents = @{
        Start  = @{ '' = 0; install = 1; uninstall = 16; both = 17 }
        Stop   = @{ '' = 0; install = 2; uninstall = 32; both = 34 }
        Remove = @{ '' = 0; install = 8; uninstall = 128; both = 136 }
    }
    $wxsControls = @(Select-Wix '//w:ServiceControl' | ForEach-Object {
            $a = Get-Attributes $_ 'Id', 'Name', 'Start', 'Stop', 'Remove', 'Wait'
            $eventBits = 0
            foreach ($k in $controlEvents.Keys) {
                $v = [string]$a[$k]
                if (-not $controlEvents[$k].ContainsKey($v)) { Fail "ServiceControl $($a['Id']): $k=`"$v`" is not checked yet" }
                $eventBits += $controlEvents[$k][$v]
            }
            ($a['Id'], $a['Name'], $eventBits, $_.ParentNode.GetAttribute('Id')) -join "`t"
        })
    $controls = @(Get-TableRows 'ServiceControl' '`ServiceControl`, `Name`, `Event`, `Component_`' |
        ForEach-Object { ($_ | ForEach-Object { [string]$_ }) -join "`t" })
    Assert-SameSet 'The ServiceControl table (service, event, component)' $wxsControls $controls

    $removeModes = @{ install = 1; uninstall = 2; both = 3 }
    $wxsRemoves = @(Select-Wix '//w:RemoveFolder' | ForEach-Object {
            $a = Get-Attributes $_ 'Id', 'On'
            if (-not $removeModes.ContainsKey([string]$a['On'])) { Fail "RemoveFolder $($a['Id']): On=`"$($a['On'])`" is not checked yet" }
            ($a['Id'], $_.ParentNode.GetAttribute('Id'), '', $_.ParentNode.ParentNode.GetAttribute('Id'), $removeModes[$a['On']]) -join "`t"
        })
    $removes = @(Get-TableRows 'RemoveFile' '`FileKey`, `Component_`, `FileName`, `DirProperty`, `InstallMode`' |
        ForEach-Object { ($_ | ForEach-Object { [string]$_ }) -join "`t" })
    Assert-SameSet 'The RemoveFile table' $wxsRemoves $removes

    $upgradeCode = '{' + @(Select-Wix '/w:Wix/w:Package')[0].GetAttribute('UpgradeCode').ToUpperInvariant() + '}'
    $otherCodes = @(Get-TableRows 'Upgrade' '`UpgradeCode`' | ForEach-Object { $_[0] } | Where-Object { $_ -ne $upgradeCode })
    if ($otherCodes.Count) { Fail "the Upgrade table names other products: $($otherCodes -join ', ')" }
    $codeProps = @($props | Where-Object { $_[0] -ceq 'UpgradeCode' })
    if ($codeProps.Count -ne 1 -or $codeProps[0][1] -ne $upgradeCode) { Fail "the UpgradeCode property is not $upgradeCode" }

    $wxsRegistry = @(Select-Wix '//w:RegistryValue')
    if (@($wxsRegistry | Where-Object { $_.GetAttribute('Root') -cne 'HKCU' }).Count) {
        Fail 'drivetek-connect.wxs writes outside HKCU, which this script does not check yet'
    }
    $registry = @(Get-TableRows 'Registry' '`Root`, `Key`, `Name`')
    foreach ($r in $registry) {
        if ($r[0] -cne '1' -or -not $r[1].StartsWith('Software\Drivetek\', [StringComparison]::OrdinalIgnoreCase)) {
            Fail "the MSI writes the registry outside HKCU\Software\Drivetek: root $($r[0]) $($r[1]) $($r[2])"
        }
    }
    if ($registry.Count -ne $wxsRegistry.Count) { Fail "the MSI writes $($registry.Count) registry values, drivetek-connect.wxs $($wxsRegistry.Count)" }

    Write-Host "verify-msi: $Msi holds the signed DrivetekConnect.exe and only what drivetek-connect.wxs builds"
} finally {
    [DrivetekMsiReader]::Close($db)
    Remove-Item -Recurse -Force -LiteralPath $work -ErrorAction SilentlyContinue
}
