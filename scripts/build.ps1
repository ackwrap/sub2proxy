#!/usr/bin/env pwsh
<#
.SYNOPSIS
    Build sub2proxy binaries locally or for multi-platform releases.
.DESCRIPTION
    Builds ./cmd/sub2proxy with embedded sing-box tags:
      with_quic,with_utls,with_wireguard,with_gvisor,with_clash_api
.EXAMPLE
    .\scripts\build.ps1
    .\scripts\build.ps1 -Version "0.2.0" -OutputDir ".\dist"
    .\scripts\build.ps1 -Release -Version "0.2.0"
#>
[CmdletBinding()]
param(
    [string]$Version = "",
    [string]$OutputDir = "dist",
    [switch]$Release
)

Set-StrictMode -Version Latest
$ErrorActionPreference = "Stop"

$RepoRoot = (Resolve-Path (Join-Path $PSScriptRoot "..")).Path
$Tags = "with_quic,with_utls,with_wireguard,with_gvisor,with_clash_api"

if ([string]::IsNullOrWhiteSpace($Version)) {
    try {
        $gitTag = (git -C $RepoRoot describe --tags --always --dirty 2>$null)
        if ($LASTEXITCODE -eq 0 -and -not [string]::IsNullOrWhiteSpace($gitTag)) {
            $Version = $gitTag.Trim()
        }
    } catch {}
    if ([string]::IsNullOrWhiteSpace($Version)) {
        $Version = "0.1.0"
    }
}

$Commit = "dev"
try {
    $gitCommit = (git -C $RepoRoot rev-parse --short HEAD 2>$null)
    if ($LASTEXITCODE -eq 0 -and -not [string]::IsNullOrWhiteSpace($gitCommit)) {
        $Commit = $gitCommit.Trim()
    }
} catch {}

$BuildDate = (Get-Date).ToUniversalTime().ToString("yyyy-MM-ddTHH:mm:ssZ")
$SingboxVersion = ""
try {
    $sbLine = Select-String -Path (Join-Path $RepoRoot "go.mod") -Pattern '^\s*github\.com/sagernet/sing-box\s+v?([^\s]+)' | Select-Object -First 1
    if ($sbLine) {
        $SingboxVersion = $sbLine.Matches[0].Groups[1].Value.Trim()
    }
} catch {}
$LdFlags = "-s -w -X main.version=$Version -X main.commit=$Commit -X main.buildDate=$BuildDate"
if (-not [string]::IsNullOrWhiteSpace($SingboxVersion)) {
    $LdFlags = "$LdFlags -X github.com/sagernet/sing-box/constant.Version=$SingboxVersion"
}

$OutPath = if ([System.IO.Path]::IsPathRooted($OutputDir)) { $OutputDir } else { Join-Path $RepoRoot $OutputDir }
New-Item -ItemType Directory -Force -Path $OutPath | Out-Null

function Invoke-BuildTarget {
    param(
        [string]$GoOS,
        [string]$GoArch,
        [string]$OutFile
    )
    Write-Host "Building $GoOS/$GoArch -> $OutFile"
    $prevGOOS = $env:GOOS
    $prevGOARCH = $env:GOARCH
    $prevCGO = $env:CGO_ENABLED
    try {
        $env:GOOS = $GoOS
        $env:GOARCH = $GoArch
        $env:CGO_ENABLED = "0"
        Push-Location $RepoRoot
        try {
            & go build -trimpath -tags $Tags -ldflags $LdFlags -o $OutFile ./cmd/sub2proxy
            if ($LASTEXITCODE -ne 0) {
                throw "go build failed for $GoOS/$GoArch (exit $LASTEXITCODE)"
            }
        } finally {
            Pop-Location
        }
    } finally {
        $env:GOOS = $prevGOOS
        $env:GOARCH = $prevGOARCH
        $env:CGO_ENABLED = $prevCGO
    }
}

if ($Release) {
    $Targets = @(
        @{ OS = "windows"; Arch = "amd64"; Ext = ".exe" },
        @{ OS = "windows"; Arch = "arm64"; Ext = ".exe" },
        @{ OS = "linux";   Arch = "amd64"; Ext = "" },
        @{ OS = "linux";   Arch = "arm64"; Ext = "" },
        @{ OS = "darwin";  Arch = "amd64"; Ext = "" },
        @{ OS = "darwin";  Arch = "arm64"; Ext = "" }
    )
    foreach ($t in $Targets) {
        $fileName = "sub2proxy-$Version-$($t.OS)-$($t.Arch)$($t.Ext)"
        Invoke-BuildTarget -GoOS $t.OS -GoArch $t.Arch -OutFile (Join-Path $OutPath $fileName)
    }
    Write-Host "Release build complete in $OutPath"
} else {
    $hostOS = (& go env GOOS).Trim()
    $hostArch = (& go env GOARCH).Trim()
    $ext = if ($hostOS -eq "windows") { ".exe" } else { "" }
    $outFile = Join-Path $OutPath "sub2proxy$ext"
    Invoke-BuildTarget -GoOS $hostOS -GoArch $hostArch -OutFile $outFile
    Write-Host "Local build complete: $outFile"
}
