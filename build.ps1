<#
Builds WinBeam into dist\. Needs the .NET 9 SDK (or newer) and Go 1.27 (or newer).
FFmpeg is downloaded once into .tools\ and checked against a pinned SHA-256.
  .\build.ps1          build
  .\build.ps1 -Test    run the tests first
#>
param([switch]$Test)
$ErrorActionPreference = 'Stop'
Set-Location $PSScriptRoot

$ffmpegUrl = 'https://github.com/BtbN/FFmpeg-Builds/releases/download/autobuild-2026-10-31-12-59/ffmpeg-n9.0.2-39-g7adfbe40dc-win64-gpl-9.0.zip'
$ffmpegSha = '693f3e224bc184b40524a62ca47526cfebaf2504414021b92fe75f677ad868b9'

function Invoke-Tool { param([string]$Exe, [string[]]$Arguments) & $Exe @Arguments; if ($LASTEXITCODE) { throw "$Exe failed with exit code $LASTEXITCODE" } }

# A Go toolchain unpacked into .tools\go wins over the one on PATH.
$go = 'go'
if (Test-Path .tools\go\bin\go.exe) {
    $go = "$PSScriptRoot\.tools\go\bin\go.exe"
    $env:GOROOT = "$PSScriptRoot\.tools\go"; $env:GOPATH = "$PSScriptRoot\.tools\gopath"; $env:GOCACHE = "$PSScriptRoot\.tools\gocache"
}

if (-not (Test-Path .tools\ffmpeg\ffmpeg.exe)) {
    New-Item -ItemType Directory -Force .tools\ffmpeg, .tools\download | Out-Null
    $ProgressPreference = 'SilentlyContinue' # makes the download much faster
    Invoke-WebRequest $ffmpegUrl -OutFile .tools\download\ffmpeg.zip -UseBasicParsing
    if ((Get-FileHash .tools\download\ffmpeg.zip -Algorithm SHA256).Hash -ne $ffmpegSha) { throw 'The FFmpeg download does not match its checksum.' }
    Expand-Archive .tools\download\ffmpeg.zip .tools\download\ffmpeg -Force
    Copy-Item .tools\download\ffmpeg\*\bin\ffmpeg.exe, .tools\download\ffmpeg\*\LICENSE.txt .tools\ffmpeg
    Remove-Item .tools\download -Recurse -Force
}

Invoke-Tool $go 'vet', '.'
if ($Test) { Invoke-Tool $go 'test', '.' }
New-Item -ItemType Directory -Force dist | Out-Null
Invoke-Tool $go 'build', '-trimpath', '-ldflags', '-s -w', '-o', 'dist\winbeamctl.exe', '.'
$env:DOTNET_CLI_TELEMETRY_OPTOUT = '1'
Invoke-Tool dotnet 'publish', 'app\WinBeam.csproj', '-c', 'Release', '-o', 'app\bin\publish', '--nologo', '-v', 'q'
Copy-Item app\bin\publish\WinBeam.exe dist
Copy-Item .tools\ffmpeg\ffmpeg.exe dist
Copy-Item .tools\ffmpeg\LICENSE.txt dist\ffmpeg-LICENSE.txt
Copy-Item LICENSE dist
Write-Host 'Done: dist\WinBeam.exe'
