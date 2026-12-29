#requires -Version 5.1
<#
.SYNOPSIS
Install CMDB for the current Windows x64 user.
.EXAMPLE
.\install.ps1
.EXAMPLE
.\install.ps1 -Version 0.0.1
#>
[CmdletBinding()]
param([string]$Version)

$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
$architecture = $env:PROCESSOR_ARCHITEW6432
if (!$architecture) { $architecture = $env:PROCESSOR_ARCHITECTURE }
if ($env:OS -ne 'Windows_NT' -or $architecture -ne 'AMD64') {
    throw 'This installer requires Windows x64.'
}

function Add-CmdbPath([string]$Value, [string]$Directory) {
    foreach ($entry in ($Value -split ';')) {
        $expanded = [Environment]::ExpandEnvironmentVariables($entry.Trim().Trim('"'))
        if ($expanded.TrimEnd('\') -eq $Directory) { return $Value }
    }
    if (!$Value) { return $Directory }
    if ($Value.EndsWith(';')) { return $Value + $Directory }
    return $Value + ';' + $Directory
}

function Install-CmdbPath([string]$Directory) {
    # Read without expanding %USERPROFILE% etc. and preserve the registry type.
    $key = [Microsoft.Win32.Registry]::CurrentUser.CreateSubKey('Environment')
    try {
        $raw = $key.GetValue('Path', $null, [Microsoft.Win32.RegistryValueOptions]::DoNotExpandEnvironmentNames)
        $kind = [Microsoft.Win32.RegistryValueKind]::ExpandString
        if ($null -ne $raw) {
            $kind = $key.GetValueKind('Path')
            if ($kind -notin 'String', 'ExpandString') { throw 'Unsupported user Path type.' }
        }
        $updated = Add-CmdbPath $raw $Directory
        if ($updated -ne $raw) {
            if ($updated.Length -ge 32767) { throw 'User Path would be too long.' }
            $key.SetValue('Path', $updated, $kind)
        }
    } finally {
        $key.Dispose()
    }
}

$root = Join-Path ([Environment]::GetFolderPath('LocalApplicationData')) 'Programs'
$target = Join-Path $root 'cmdb'
if ($target.Contains(';')) { throw 'Cannot add an installation directory containing semicolons to Path.' }
[void][IO.Directory]::CreateDirectory($root)
$id = [guid]::NewGuid().ToString('N')
$work = Join-Path $root "cmdb-install-$id"
$stage = Join-Path $work 'stage'
$backup = Join-Path $root "cmdb-backup-$id"
$marker = '.cmdb-install'
$repo = 'longkeyy/cmdb'
$files = @('cmdb.exe', 'lbug_shared.dll', 'libfts.lbug_extension', 'README.md', 'REMOTE.md', 'LadybugDB.txt')
$tls = [Net.ServicePointManager]::SecurityProtocol
$lock = [IO.File]::Open((Join-Path $root '.cmdb-install.lock'), 'OpenOrCreate', 'ReadWrite', 'None')
try {
    if ($PSVersionTable.PSVersion.Major -eq 5) {
        [Net.ServicePointManager]::SecurityProtocol = $tls -bor [Net.SecurityProtocolType]::Tls12
    }
    if (!$PSBoundParameters.ContainsKey('Version')) {
        $release = Invoke-RestMethod -Uri "https://api.github.com/repos/$repo/releases/latest" -TimeoutSec 30
        $Version = $release.tag_name
    }
    if ($Version -notmatch '\A[0-9]+\.[0-9]+\.[0-9]+\z') { throw 'Expected a release version X.Y.Z.' }

    $existing = Test-Path -LiteralPath $target
    if ($existing) {
        $item = Get-Item -LiteralPath $target -Force
        $stamp = Join-Path $target $marker
        if (!$item.PSIsContainer -or ($item.Attributes -band [IO.FileAttributes]::ReparsePoint) -or
            !(Test-Path -LiteralPath $stamp -PathType Leaf) -or [IO.File]::ReadAllText($stamp) -ne $repo) {
            throw "Unmanaged installation at $target. Move it aside before installing."
        }
    }

    [void][IO.Directory]::CreateDirectory($stage)
    $name = "cmdb_${Version}_windows_amd64.zip"
    $url = "https://github.com/$repo/releases/download/$Version"
    $archive = Join-Path $work $name
    $checksums = Join-Path $work 'SHA256SUMS'
    Invoke-WebRequest -UseBasicParsing -Uri "$url/SHA256SUMS" -OutFile $checksums -TimeoutSec 60
    $pattern = '^([0-9a-f]{64})\s+\*?' + [regex]::Escape($name) + '$'
    $entries = @(Get-Content -LiteralPath $checksums | Where-Object { $_ -match $pattern })
    if ($entries.Count -ne 1) { throw "Missing or ambiguous SHA256SUMS entry for $name." }
    Invoke-WebRequest -UseBasicParsing -Uri "$url/$name" -OutFile $archive -TimeoutSec 300
    if ((Get-FileHash -LiteralPath $archive -Algorithm SHA256).Hash -ne $entries[0].Substring(0, 64)) {
        throw "SHA-256 mismatch for $name."
    }

    Add-Type -AssemblyName System.IO.Compression.FileSystem
    $zip = [IO.Compression.ZipFile]::OpenRead($archive)
    try {
        foreach ($file in $files) {
            $entry = $zip.GetEntry($file)
            if (!$entry -or !$entry.Length) { throw "Missing or empty release file: $file" }
            [IO.Compression.ZipFileExtensions]::ExtractToFile($entry, (Join-Path $stage $file))
        }
    } finally {
        $zip.Dispose()
    }
    [IO.File]::WriteAllText((Join-Path $stage $marker), $repo)
    & (Join-Path $stage 'cmdb.exe') --help | Out-Null
    if ($LASTEXITCODE -ne 0) { throw 'The downloaded CMDB executable failed its startup check.' }

    $moved = $false
    $installed = $false
    try {
        if ($existing) {
            [IO.Directory]::Move($target, $backup)
            $moved = $true
        }
        [IO.Directory]::Move($stage, $target)
        $installed = $true
        Install-CmdbPath $target
    } catch {
        if ($installed) { [IO.Directory]::Move($target, $stage) }
        if ($moved) { [IO.Directory]::Move($backup, $target) }
        throw
    }
    $env:Path = Add-CmdbPath $env:Path $target
    # Ask Explorer to refresh the environment inherited by new shells.
    try {
        if (!('Cmdb.EnvironmentChange' -as [type])) {
            Add-Type -Namespace Cmdb -Name EnvironmentChange -MemberDefinition @'
[System.Runtime.InteropServices.DllImport("user32.dll", CharSet = System.Runtime.InteropServices.CharSet.Unicode)]
public static extern System.IntPtr SendMessageTimeout(System.IntPtr hwnd, uint msg, System.UIntPtr wparam,
    string lparam, uint flags, uint timeout, out System.UIntPtr result);
'@
        }
        $result = [UIntPtr]::Zero
        [void][Cmdb.EnvironmentChange]::SendMessageTimeout([IntPtr]65535, 26, [UIntPtr]::Zero, 'Environment', 2, 2000, [ref]$result)
    } catch {
        Write-Warning 'Sign out and back in to refresh Path for other applications.'
    }
    Write-Host "CMDB $Version installed in $target. Run cmdb init to initialize the database."
    if ($moved) { Write-Host "Previous installation retained in $backup" }
} finally {
    $lock.Dispose()
    [Net.ServicePointManager]::SecurityProtocol = $tls
    if (Test-Path -LiteralPath $work) {
        Remove-Item -LiteralPath $work -Recurse -Force -ErrorAction SilentlyContinue
    }
}
