<#
.SYNOPSIS
    Cross-compile every entrypoint under ./cmd into ./dist/<os>_<arch>/.
.DESCRIPTION
    Builds each subdirectory of ./cmd as a separate binary. Version,
    commit, and build date are injected via -ldflags.
#>

[CmdletBinding()]
param(
    [Parameter(Mandatory = $false)]
    [string]$TargetList = "linux/arm64", # Переименовано, чтобы избежать конфликта с $target

    [Parameter(Mandatory = $false)]
    [string]$LdFlags = "",

    [Parameter(Mandatory = $false)]
    [switch]$NoStrip,

    [Parameter(Mandatory = $false)]
    [string]$Output = "./dist"
)

$ErrorActionPreference = "Stop"

# ─────────────────────────────────────────────────────────────────────────
#  Build metadata
# ─────────────────────────────────────────────────────────────────────────

function Get-GitValue {
    param(
        [string[]]$GitArgs, # Переименовано из $Args
        [string]$Default
    )
    try {
        $v = & git @GitArgs 2>$null
        if ($LASTEXITCODE -ne 0 -or [string]::IsNullOrWhiteSpace($v)) {
            return $Default
        }
        return $v.Trim()
    } catch {
        return $Default
    }
}

$version = Get-GitValue @("describe", "--tags", "--always", "--dirty") "dev"
$commit  = Get-GitValue @("rev-parse", "--short", "HEAD") "none"
$date    = (Get-Date -Format "yyyy-MM-ddTHH:mm:ssZ")

$metaFlags = @(
    "-X", "main.buildVersion=$version",
    "-X", "main.buildCommit=$commit",
    "-X", "main.buildDate=$date"
) -join " "

# ─────────────────────────────────────────────────────────────────────────
#  Discovery
# ─────────────────────────────────────────────────────────────────────────

if (-not (Test-Path "./cmd")) {
    Write-Host "[-] Error: ./cmd directory not found." -ForegroundColor Red
    exit 1
}

$apps = @(Get-ChildItem -Path "./cmd" -Directory)
if ($apps.Count -eq 0) {
    Write-Host "[-] Error: no entrypoints found in ./cmd." -ForegroundColor Red
    exit 1
}

# ─────────────────────────────────────────────────────────────────────────
#  Target parsing
# ─────────────────────────────────────────────────────────────────────────

$targets = [System.Collections.ArrayList]::new()

# Используем $TargetList вместо $Target
foreach ($t in $TargetList.Split(",")) {
    $t = $t.Trim()
    if ([string]::IsNullOrWhiteSpace($t)) { continue }

    $parts = $t.Split("/")
    if ($parts.Count -ne 2) {
        Write-Host "[-] Error: invalid target '$t'. Expected 'os/arch'." -ForegroundColor Red
        exit 1
    }
    
    $os = $parts[0].ToLower()
    $arch = $parts[1].ToLower()
    
    if ([string]::IsNullOrWhiteSpace($os) -or [string]::IsNullOrWhiteSpace($arch)) {
        Write-Host "[-] Error: invalid target '$t'. OS or Arch is empty." -ForegroundColor Red
        exit 1
    }

    $null = $targets.Add([PSCustomObject]@{
        OS   = $os
        Arch = $arch
        Raw  = $t
    })
}

if ($targets.Count -eq 0) {
    Write-Host "[-] Error: no valid targets provided." -ForegroundColor Red
    exit 1
}

# ─────────────────────────────────────────────────────────────────────────
#  Build loop
# ─────────────────────────────────────────────────────────────────────────

$oldGoos   = $env:GOOS
$oldGoarch = $env:GOARCH
$anyFailure = $false

try {
    # Используем $currentTarget вместо $target
    foreach ($currentTarget in $targets) {
        $env:GOOS   = $currentTarget.OS
        $env:GOARCH = $currentTarget.Arch

        $ext = if ($currentTarget.OS -eq "windows") { ".exe" } else { "" }
        $distDir = Join-Path $Output "$($currentTarget.OS)_$($currentTarget.Arch)"

        Write-Host ""
        Write-Host "[!] Target: $($currentTarget.OS)/$($currentTarget.Arch)" -ForegroundColor Cyan

        if (-not (Test-Path $distDir)) {
            New-Item -ItemType Directory -Path $distDir -Force | Out-Null
        }

        $stripFlags = ""
        if (-not $NoStrip -and ($currentTarget.OS -eq "linux" -or $currentTarget.OS -eq "darwin")) {
            $stripFlags = "-s -w"
        }

        $parts = @()
        if ($stripFlags)  { $parts += $stripFlags }
        if ($metaFlags)   { $parts += $metaFlags }
        if ($LdFlags)     { $parts += $LdFlags }
        $finalLdFlags = $parts -join " "

        Write-Host "    version: $version ($commit, $date)" -ForegroundColor Gray
        if ($stripFlags) {
            Write-Host "    strip:   $stripFlags" -ForegroundColor Gray
        }

        $seenNames = New-Object System.Collections.Generic.HashSet[string]

        foreach ($app in $apps) {
            $appName = $app.Name
            $sourcePath = "./cmd/$appName"
            $outputFile = "$appName$ext"
            $outputPath = Join-Path $distDir $outputFile

            if ($seenNames.Contains($outputFile)) {
                Write-Host "    [!] Duplicate target skipped: $outputFile" -ForegroundColor Yellow
                continue
            }
            $null = $seenNames.Add($outputFile)

            Write-Host "    -> $appName" -ForegroundColor Gray

            $buildArgs = [System.Collections.ArrayList]@("build", "-trimpath", "-o", $outputPath)
            if ($finalLdFlags) {
                $null = $buildArgs.Add("-ldflags=$finalLdFlags")
            }
            $null = $buildArgs.Add($sourcePath)

            & go @buildArgs
            if ($LASTEXITCODE -ne 0) {
                Write-Host "    [-] FAILED: $appName" -ForegroundColor Red
                $anyFailure = $true
                continue
            }

            $info = Get-Item $outputPath
            $sizeKb = [math]::Round($info.Length / 1KB, 1)

            if ($currentTarget.OS -eq "windows") {
                $absolute = [System.IO.Path]::GetFullPath($outputPath)
                $esc = [char]27
                $hyperlink = "${esc}]8;;file://$absolute${esc}\$outputPath${esc}]8;;${esc}\"
                Write-Host "    [+] $sizeKb KB  " -NoNewline -ForegroundColor Green
                Write-Host $hyperlink -ForegroundColor Cyan
            } else {
                Write-Host "    [+] $sizeKb KB  $outputPath" -ForegroundColor Green
            }
        }
    }
} finally {
    $env:GOOS   = $oldGoos
    $env:GOARCH = $oldGoarch
}

Write-Host ""
if ($anyFailure) {
    Write-Host "[-] Build finished with errors." -ForegroundColor Red
    exit 1
}
Write-Host "[+] All builds completed successfully." -ForegroundColor Green