<#
.SYNOPSIS
    Build and deploy getmygeo to the remote target via SSH/SCP.
#>

[CmdletBinding()]
param(
    [string]$RemoteUser = "root",
    [string]$RemoteHost = "rt",
    [string]$Target     = "linux/arm64"
)

$ErrorActionPreference = "Stop"

# ─────────────────────────────────────────────────────────────────────────
# Settings (paths relative to this script)
# ─────────────────────────────────────────────────────────────────────────
$BackendRoot = $PSScriptRoot
$SSH_Target  = "$RemoteUser@$RemoteHost"
$ServiceName = "getmygeo"
$RemotePath  = "/usr/bin/$ServiceName"
$TargetDir   = $Target.Replace("/", "_")

$BuildScript = Join-Path -Path $BackendRoot -ChildPath "build.ps1"
$LocalBinary = Join-Path -Path $BackendRoot -ChildPath "dist\$TargetDir\$ServiceName"

# ─────────────────────────────────────────────────────────────────────────
# Step 1: Run compilation
# ─────────────────────────────────────────────────────────────────────────
Write-Host "=== Starting Build ($Target) ===" -ForegroundColor Cyan

Push-Location $BackendRoot
try {
    & $BuildScript -TargetList $Target
    if ($LASTEXITCODE -ne 0) {
        Write-Host "[-] Error: Build stage failed." -ForegroundColor Red
        exit 1
    }
} finally {
    Pop-Location
}

if (-not (Test-Path $LocalBinary)) {
    Write-Host "[-] Error: Target binary not found at $LocalBinary" -ForegroundColor Red
    exit 1
}

# ─────────────────────────────────────────────────────────────────────────
# Step 2: Stop service
# ─────────────────────────────────────────────────────────────────────────
Write-Host "=== Starting Remote Deployment ===" -ForegroundColor Magenta
Write-Host "1. Stopping service..." -ForegroundColor Yellow

# Игнорируем ошибку остановки, если сервис уже был остановлен
ssh $SSH_Target "/etc/init.d/$ServiceName stop" 2>$null


# ─────────────────────────────────────────────────────────────────────────
# Step 3: SCP Upload
# ─────────────────────────────────────────────────────────────────────────
Write-Host "2. Uploading new binary from: $LocalBinary" -ForegroundColor Yellow
scp $LocalBinary "${SSH_Target}:${RemotePath}"

if ($LASTEXITCODE -ne 0) {
    Write-Host "[-] Error: SCP failed." -ForegroundColor Red
    exit 1
}

# ─────────────────────────────────────────────────────────────────────────
# Step 4: Verify via MD5 Hash
# ─────────────────────────────────────────────────────────────────────────
Write-Host "3. Verifying uploaded file integrity..." -ForegroundColor Yellow

# Получаем локальный MD5 (берем только саму строчку хэша и переводим в нижний регистр)
$LocalHash = (Get-FileHash $LocalBinary -Algorithm MD5).Hash.ToLower()

# Получаем удаленный MD5 через ssh (утилита md5sum есть почти везде, включая OpenWrt и Ubuntu)
$RemoteHashRaw = ssh $SSH_Target "md5sum $RemotePath" 2>$null

if ($LASTEXITCODE -ne 0 -or [string]::IsNullOrWhiteSpace($RemoteHashRaw)) {
    Write-Host "[-] Error: Could not calculate remote MD5 hash." -ForegroundColor Red
    exit 1
}

# Из вывода "hash /path/to/file" забираем только первый элемент (сам хэш)
$RemoteHash = ($RemoteHashRaw -split " ")[0].ToLower()

# Сравниваем хэши
if ($LocalHash -eq $RemoteHash) {
    Write-Host "[+] Success: MD5 hashes match ($LocalHash)." -ForegroundColor Green
} else {
    Write-Host "[-] Error: Hash mismatch! Local: $LocalHash, Remote: $RemoteHash" -ForegroundColor Red
    exit 1
}

# ─────────────────────────────────────────────────────────────────────────
# Step 5: Permissions and Start
# ─────────────────────────────────────────────────────────────────────────
Write-Host "4. Starting service..." -ForegroundColor Yellow
ssh $SSH_Target "chmod 0755 $RemotePath && /etc/init.d/$ServiceName start"

if ($LASTEXITCODE -ne 0) {
    Write-Host "[-] Error: Failed to start service." -ForegroundColor Red
    exit 1
}

<#
# ─────────────────────────────────────────────────────────────────────────
# Step 6: Log check
# ─────────────────────────────────────────────────────────────────────────
Write-Host "5. Monitoring logs..." -ForegroundColor Yellow
Start-Sleep -Seconds 1
ssh $SSH_Target "logread | grep -i $ServiceName | tail -n 10"

Write-Host "[SUCCESS] Deployed successfully!" -ForegroundColor Green
#>