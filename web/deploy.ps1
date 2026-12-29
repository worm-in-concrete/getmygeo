<#
.SYNOPSIS
    Build and deploy getmygeo frontend to the remote LuCI target via SSH/SCP.
#>

[CmdletBinding()]
param(
    [string]$RemoteUser = "root",
    [string]$RemoteHost = "rt"
)

$ErrorActionPreference = "Stop"

# ─────────────────────────────────────────────────────────────────────────
# Пути (относительно расположения этого скрипта)
# ─────────────────────────────────────────────────────────────────────────
$WebRoot     = $PSScriptRoot
$SSH_Target  = "$RemoteUser@$RemoteHost"

$StageDir    = Join-Path -Path $WebRoot -ChildPath "dist\stage"
$BuiltApi    = Join-Path -Path $WebRoot -ChildPath "dist\api.js"
$RemoteAsset = "/www/luci-static/resources/getmygeo/api.js"

# ─────────────────────────────────────────────────────────────────────────
# Шаг 1: Сборка фронтенда
# ─────────────────────────────────────────────────────────────────────────
Write-Host "=== Starting Frontend Build ===" -ForegroundColor Cyan

Push-Location $WebRoot
try {
    npm run build
    if ($LASTEXITCODE -ne 0) {
        throw "npm run build failed (exit $LASTEXITCODE)."
    }
} finally {
    Pop-Location
}

if (-not (Test-Path $BuiltApi)) {
    Write-Host "[-] Error: Built asset not found at $BuiltApi" -ForegroundColor Red
    exit 1
}

# ─────────────────────────────────────────────────────────────────────────
# Шаг 2: Подготовка дерева файлов для OpenWrt в dist\stage
# ─────────────────────────────────────────────────────────────────────────
Write-Host "=== Staging OpenWrt Layout ===" -ForegroundColor Cyan

if (Test-Path $StageDir) {
    Remove-Item -Path $StageDir -Recurse -Force
}

$ResDir   = Join-Path -Path $StageDir -ChildPath "www\luci-static\resources\getmygeo"
$ViewDir  = Join-Path -Path $StageDir -ChildPath "www\luci-static\resources\view\getmygeo"
$AclDir   = Join-Path -Path $StageDir -ChildPath "usr\share\rpcd\acl.d"
$MenuDir  = Join-Path -Path $StageDir -ChildPath "usr\share\luci\menu.d"

New-Item -ItemType Directory -Path $ResDir, $ViewDir, $AclDir, $MenuDir -Force | Out-Null

Copy-Item -Path $BuiltApi -Destination (Join-Path $ResDir "api.js") -Force
Copy-Item -Path (Join-Path $WebRoot "dist\build-hash.txt") -Destination (Join-Path $ResDir "build-hash.txt") -Force
Copy-Item -Path (Join-Path $WebRoot "src\luci\modal*.js") -Destination $ResDir -Force
Copy-Item -Path (Join-Path $WebRoot "src\style\*.css") -Destination $ResDir -Force
Copy-Item -Path (Join-Path $WebRoot "src\luci\view\*.js") -Destination $ViewDir -Force
Copy-Item -Path (Join-Path $WebRoot "openwrt\acl.d\luci-app-getmygeo.json") -Destination (Join-Path $AclDir "luci-app-getmygeo.json") -Force
Copy-Item -Path (Join-Path $WebRoot "openwrt\menu\luci-app-getmygeo.json") -Destination (Join-Path $MenuDir "luci-app-getmygeo.json") -Force

# ─────────────────────────────────────────────────────────────────────────
# Шаг 3: Загрузка всех файлов через SCP в корень роутера
# ─────────────────────────────────────────────────────────────────────────
Write-Host "=== Starting Remote Deployment ($SSH_Target) ===" -ForegroundColor Magenta
Write-Host "1. Uploading staged assets to / ..." -ForegroundColor Yellow

$StageGlob = Join-Path -Path $StageDir -ChildPath "*"
scp -r $StageGlob "${SSH_Target}:/"

if ($LASTEXITCODE -ne 0) {
    Write-Host "[-] Error: SCP upload failed." -ForegroundColor Red
    exit 1
}

# ─────────────────────────────────────────────────────────────────────────
# Шаг 4: Проверка целостности по MD5 ключевых файлов
# ─────────────────────────────────────────────────────────────────────────
Write-Host "2. Verifying uploaded file integrity..." -ForegroundColor Yellow

$CheckPairs = @(
    @{ Local = $BuiltApi;                                                 Remote = $RemoteAsset },
    @{ Local = (Join-Path $ResDir  "build-hash.txt");                     Remote = "/www/luci-static/resources/getmygeo/build-hash.txt" },
    @{ Local = (Join-Path $ResDir  "modal.js");                           Remote = "/www/luci-static/resources/getmygeo/modal.js" },
    @{ Local = (Join-Path $ResDir  "modal-list.js");                      Remote = "/www/luci-static/resources/getmygeo/modal-list.js" },
    @{ Local = (Join-Path $ResDir  "tile.css");                           Remote = "/www/luci-static/resources/getmygeo/tile.css" },
    @{ Local = (Join-Path $ResDir  "inspect.css");                        Remote = "/www/luci-static/resources/getmygeo/inspect.css" },
    @{ Local = (Join-Path $ResDir  "about.css");                          Remote = "/www/luci-static/resources/getmygeo/about.css" },
    @{ Local = (Join-Path $ViewDir "lists.js");                           Remote = "/www/luci-static/resources/view/getmygeo/lists.js" },
    @{ Local = (Join-Path $ViewDir "inspect.js");                         Remote = "/www/luci-static/resources/view/getmygeo/inspect.js" },
    @{ Local = (Join-Path $ViewDir "config.js");                          Remote = "/www/luci-static/resources/view/getmygeo/config.js" },
    @{ Local = (Join-Path $ViewDir "about.js");                           Remote = "/www/luci-static/resources/view/getmygeo/about.js" }
)

foreach ($pair in $CheckPairs) {
    $LocalHash = (Get-FileHash $pair.Local -Algorithm MD5).Hash.ToLower()
    $RemoteHashRaw = ssh $SSH_Target "md5sum $($pair.Remote)" 2>$null

    if ($LASTEXITCODE -ne 0 -or [string]::IsNullOrWhiteSpace($RemoteHashRaw)) {
        Write-Host "[-] Error: Could not calculate remote MD5 hash for $($pair.Remote)." -ForegroundColor Red
        exit 1
    }

    $RemoteHash = ($RemoteHashRaw -split " ")[0].ToLower()
    if ($LocalHash -ne $RemoteHash) {
        Write-Host "[-] Error: Hash mismatch for $($pair.Remote)! Local: $LocalHash, Remote: $RemoteHash" -ForegroundColor Red
        exit 1
    }
    Write-Host "[+] MD5 ok: $($pair.Remote) ($LocalHash)" -ForegroundColor Green
}

# ─────────────────────────────────────────────────────────────────────────
# Шаг 5: Очистка кеша LuCI и перезапуск rpcd / uhttpd
# ─────────────────────────────────────────────────────────────────────────
Write-Host "3. Clearing LuCI caches and restarting rpcd and uhttpd..." -ForegroundColor Yellow

ssh $SSH_Target "rm -rf /tmp/luci-indexcache* /tmp/luci-modulecache/* && /etc/init.d/rpcd restart && /etc/init.d/uhttpd restart" 2>$null

Write-Host "[SUCCESS] Frontend deployed successfully!" -ForegroundColor Green
