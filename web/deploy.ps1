<#
.SYNOPSIS
    Build and deploy getmygeo frontend to the remote LuCI target via SSH/SCP.
#>

[CmdletBinding()]
param()

$ErrorActionPreference = "Stop"

# ─────────────────────────────────────────────────────────────────────────
# Настройки
# ─────────────────────────────────────────────────────────────────────────
$RemoteUser  = "root"
$RemoteHost  = "rt"
$SSH_Target  = "$RemoteUser@$RemoteHost"

# Локальная папка с собранными файлами и маской для отправки
$LocalDist   = Join-Path -Path $PWD -ChildPath "dist\*"

# Точный путь до собранного JS-файла для проверки MD5 хэша
# Перенаправлено на api.js по пути /www/luci-static/resources/view/getmygeo/api.js
$LocalAsset  = Join-Path -Path $PWD -ChildPath "dist\www\luci-static\resources\view\getmygeo\api.js"
$RemoteAsset = "/www/luci-static/resources/view/getmygeo/api.js"

# ─────────────────────────────────────────────────────────────────────────
# Шаг 1: Запуск сборки фронтенда
# ─────────────────────────────────────────────────────────────────────────
Write-Host "=== Starting Frontend Build ===" -ForegroundColor Cyan

# Запускаем сборку через npm
npm run build

if ($LASTEXITCODE -ne 0) {
    Write-Host "[-] Error: Webpack build failed." -ForegroundColor Red
    exit 1
}

if (-not (Test-Path $LocalAsset)) {
    Write-Host "[-] Error: Built asset not found at $LocalAsset" -ForegroundColor Red
    exit 1
}

# ─────────────────────────────────────────────────────────────────────────
# Шаг 2: Загрузка всех файлов через SCP в корень роутера
# ─────────────────────────────────────────────────────────────────────────
Write-Host "=== Starting Remote Deployment ===" -ForegroundColor Magenta
Write-Host "1. Uploading assets recursively to root (/) ..." -ForegroundColor Yellow

# Рекурсивная отправка всего содержимого папки dist в корень роутера
scp -r $LocalDist "${SSH_Target}:/"

if ($LASTEXITCODE -ne 0) {
    Write-Host "[-] Error: SCP upload failed." -ForegroundColor Red
    exit 1
}

# ─────────────────────────────────────────────────────────────────────────
# Шаг 3: Проверка целостности по MD5 основного файла api.js
# ─────────────────────────────────────────────────────────────────────────
Write-Host "2. Verifying uploaded file integrity..." -ForegroundColor Yellow

# Получаем локальный MD5
$LocalHash = (Get-FileHash $LocalAsset -Algorithm MD5).Hash.ToLower()

# Получаем удаленный MD5
$RemoteHashRaw = ssh $SSH_Target "md5sum $RemoteAsset" 2>$null

if ($LASTEXITCODE -ne 0 -or [string]::IsNullOrWhiteSpace($RemoteHashRaw)) {
    Write-Host "[-] Error: Could not calculate remote MD5 hash." -ForegroundColor Red
    exit 1
}

# Извлекаем хэш из строки ответа md5sum
$RemoteHash = ($RemoteHashRaw -split " ")[0].ToLower()

if ($LocalHash -eq $RemoteHash) {
    Write-Host "[+] Success: MD5 hashes match ($LocalHash)." -ForegroundColor Green
} else {
    Write-Host "[-] Error: Hash mismatch! Local: $LocalHash, Remote: $RemoteHash" -ForegroundColor Red
    exit 1
}

# ─────────────────────────────────────────────────────────────────────────
# Шаг 4: Очистка кеша LuCI / uhttpd (БЕЗ использования rm)
# ─────────────────────────────────────────────────────────────────────────
Write-Host "3. Restarting web server..." -ForegroundColor Yellow

# Команда rm удалена. Для сброса кэша без удаления файлов перезапускаем uhttpd.
# Если LuCI продолжит отдавать старый индекс, используйте стандартный перезапуск сервиса luci (при наличии) 
# или очистку через перезагрузку роутера.
ssh $SSH_Target "/etc/init.d/uhttpd restart" 2>$null

Write-Host "[SUCCESS] Frontend deployed successfully!" -ForegroundColor Green
