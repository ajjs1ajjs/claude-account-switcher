# Local Windows build and checks for Claude Switch (ajjs1ajjs/claude-account-switcher).
# Usage:
#   powershell -NoProfile -File .\scripts\Build-Local.ps1
#   powershell -NoProfile -File .\scripts\Build-Local.ps1 -SkipTests
#   powershell -NoProfile -File .\scripts\Build-Local.ps1 -Version 0.5.0
param(
    [switch]$SkipTests,
    [string]$Version
)

$ErrorActionPreference = 'Stop'
$RepoRoot = Split-Path -Parent $PSScriptRoot
Push-Location $RepoRoot
try {
    if (-not (Get-Command go -ErrorAction SilentlyContinue)) {
        throw 'go not found in PATH'
    }

    if (-not $Version) {
        $mainGo = [IO.File]::ReadAllText((Join-Path $RepoRoot 'main.go'))
        if ($mainGo -notmatch '(?m)^(?:const|var)\s+version\s*=\s*"([^"]+)"') {
            throw 'Could not parse version from main.go'
        }
        $Version = $Matches[1]
    }
    $Version = $Version.TrimStart('v')

    if (-not $SkipTests) {
        & go vet ./...
        if ($LASTEXITCODE -ne 0) { throw "go vet failed ($LASTEXITCODE)" }
        & go test -race ./...
        if ($LASTEXITCODE -ne 0) { throw "go test -race failed ($LASTEXITCODE)" }
    }

    & go run github.com/tc-hib/go-winres@v0.3.3 make --arch amd64 --product-version "$Version.0" --file-version "$Version.0"
    if ($LASTEXITCODE -ne 0) { throw "go-winres failed ($LASTEXITCODE)" }

    $distDir = Join-Path $RepoRoot 'dist'
    New-Item -ItemType Directory -Path $distDir -Force | Out-Null
    $outName = 'claude-account-switcher-windows-amd64.exe'
    $outPath = Join-Path $distDir $outName

    & go build -ldflags "-H=windowsgui -s -w -X main.version=$Version" -o $outPath .
    if ($LASTEXITCODE -ne 0) { throw "go build failed ($LASTEXITCODE)" }

    $hash = (Get-FileHash -LiteralPath $outPath -Algorithm SHA256).Hash.ToLowerInvariant()
    $shaPath = $outPath + '.sha256'
    [IO.File]::WriteAllText($shaPath, "$hash  $outName`n", [Text.UTF8Encoding]::new($false))

    Write-Host "Built Claude Switch v$Version -> $outPath"
    Write-Host "SHA256: $hash  $outName"
} finally {
    Remove-Item -LiteralPath (Join-Path $RepoRoot 'rsrc_windows_amd64.syso') -ErrorAction SilentlyContinue
    Pop-Location
}
