<#
Builds WinBeam into dist\. Needs the .NET 9 SDK (or newer) and Go 1.27 (or newer).
FFmpeg is downloaded once into .tools\ and checked against a pinned SHA-256.
  .\build.ps1          build
  .\build.ps1 -Test    run the tests first
  .\build.ps1 -Package 1.2.3
                       also make the release ZIP, which needs no .NET on the PC
#>
param([switch]$Test, [string]$Package)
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

if (-not $Package) { return }
if ($Package -notmatch '^\d+\.\d+\.\d+$') { throw 'The version must look like 1.2.3.' }

$root = "$PSScriptRoot\dist\package"; $out = "$root\WinBeam"
if (Test-Path $root) { Remove-Item $root -Recurse -Force }
New-Item -ItemType Directory $out | Out-Null

# The window with its own .NET. The native libraries stay separate files: packed
# into the exe, they would be unpacked to a folder that other programs can write to.
Invoke-Tool dotnet 'publish', 'app\WinBeam.csproj', '-c', 'Release', '-o', $out, '--self-contained', 'true', '-p:EnableCompressionInSingleFile=true', "-p:Version=$Package", '--nologo', '-v', 'q'
Copy-Item dist\winbeamctl.exe, dist\ffmpeg.exe, LICENSE $out
Set-Content "$out\READ ME.txt" -Encoding UTF8 @"
WinBeam $Package

1. Unpack the whole ZIP file.
2. Run WinBeam.exe and press Install. Save the password it shows.
3. On another device, open the address shown in the window.

1. Rozpakuj cały plik ZIP.
2. Uruchom WinBeam.exe i kliknij Zainstaluj. Zapisz podane hasło.
3. Na innym urządzeniu otwórz adres widoczny w oknie.

To remove WinBeam, run in an administrator terminal: winbeamctl.exe uninstall
Aby usunąć WinBeam, uruchom w terminalu administratora: winbeamctl.exe uninstall

https://github.com/Thioby/WinBeam
"@

# Licences of everything in the package.
$licences = "$out\licenses"
New-Item -ItemType Directory $licences | Out-Null
Copy-Item .tools\ffmpeg\LICENSE.txt "$licences\FFmpeg.txt"
$build = [regex]::Match($ffmpegUrl, 'download/([^/]+)/ffmpeg-(n[\d.]+-\d+-g(\w+))').Groups
Set-Content "$licences\FFmpeg source.txt" -Encoding UTF8 @"
ffmpeg.exe is an unmodified build of FFmpeg $($build[2].Value), a separate program
under the GNU General Public License, version 3 (see FFmpeg.txt).

Source code:         https://github.com/FFmpeg/FFmpeg/tree/$($build[3].Value)
Build scripts and
library sources:     https://github.com/BtbN/FFmpeg-Builds/tree/$($build[1].Value)
Original download:   $ffmpegUrl
"@
function Add-Licence { param([string]$Name, [string]$Folder)
    $files = Get-ChildItem $Folder -File | Where-Object { $_.Name -match '^(LICEN[SC]E|COPYING|NOTICE|PATENTS|THIRD-PARTY-NOTICES)' }
    if (-not $files) { throw "No licence found for $Name in $Folder" }
    foreach ($f in $files) { "=" * 78; "$Name - $($f.Name)"; "=" * 78; ''; Get-Content $f.FullName -Encoding UTF8; '' }
}
$text = @(Add-Licence 'Go' (& $go env GOROOT))
& $go list -deps -f '{{with .Module}}{{if not .Main}}{{.Path}} {{.Version}}|{{.Dir}}{{end}}{{end}}' . | Sort-Object -Unique | Where-Object { $_ } | ForEach-Object { $n, $d = $_ -split '\|'; $text += Add-Licence $n $d }
Set-Content "$licences\Go libraries.txt" $text -Encoding UTF8
$packs = "$((& dotnet nuget locals global-packages --list) -replace '^global-packages:\s*')"
$text = @()
foreach ($p in 'microsoft.netcore.app.runtime.win-x64', 'microsoft.windowsdesktop.app.runtime.win-x64') {
    $v = Get-ChildItem "$packs\$p" -Directory | Where-Object Name -like '9.*' | Sort-Object { [version]$_.Name } | Select-Object -Last 1
    $text += Add-Licence "$p $($v.Name)" $v.FullName
}
Set-Content "$licences\.NET.txt" $text -Encoding UTF8

$zip = "dist\WinBeam-$Package-win-x64.zip"
if (Test-Path $zip) { Remove-Item $zip }
Compress-Archive $out $zip
"$((Get-FileHash $zip -Algorithm SHA256).Hash.ToLower())  $(Split-Path $zip -Leaf)" | Set-Content "$zip.sha256" -Encoding ASCII
Write-Host "Done: $zip"
