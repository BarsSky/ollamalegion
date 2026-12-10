# compact-docker-vhdx.ps1 — вернуть место хосту, сжав диск данных Docker Desktop.
#
# ЗАЧЕМ (живой факт 2026-12-10). После prune и удаления моделей `docker system df`
# показывает гигабайты свободными ВНУТРИ гостевой ФС, а `D:\Docker\disk\docker_data.vhdx`
# не уменьшается и `compact vdisk` «ничего не освобождает». Причина: ext4 внутри
# Docker Desktop смонтирован БЕЗ `discard`, поэтому удалённые блоки не сообщаются
# хосту; VHDX не знает, что они свободны, и сжимать ему нечего. Нужен `fstrim`
# ДО остановки Docker, и только потом compact vdisk.
#
# Скрипт делает ровно это:
#   1. fstrim диска данных изнутри (пока Docker жив);
#   2. останавливает Docker Desktop и WSL-дистрибутив docker-desktop;
#   3. diskpart: attach vdisk readonly + compact vdisk + detach vdisk;
#   4. печатает размер vhdx до/после и свободное место на его томе;
#   5. поднимает Docker Desktop обратно (если не указан -KeepStopped).
#
# ТРЕБУЕТ ПРАВ АДМИНИСТРАТОРА: diskpart attach/compact без elevation не работает.
# Запуск из обычной консоли даст понятное сообщение и код 2.
#
# Пример:
#   Start-Process powershell -Verb RunAs -ArgumentList @(
#     '-NoProfile','-ExecutionPolicy','Bypass','-File',
#     'C:\Ollama\ollamalegion\scripts\compact-docker-vhdx.ps1'
#   )
#
# Параметры:
#   -VhdxPath   путь к docker_data.vhdx (по умолчанию ищется в типовых местах)
#   -KeepStopped не поднимать Docker Desktop после сжатия
#   -SkipFstrim  не делать fstrim (НЕ рекомендуется: compact почти не даст эффекта)
#   -DryRun      показать план и размеры, ничего не останавливая
[CmdletBinding()]
param(
    [string]$VhdxPath = '',
    [switch]$KeepStopped,
    [switch]$SkipFstrim,
    [switch]$DryRun
)

$ErrorActionPreference = 'Stop'

function Write-Step([string]$Text) { Write-Host ''; Write-Host "== $Text ==" -ForegroundColor Cyan }
function Get-GB([long]$Bytes) { return [math]::Round($Bytes / 1GB, 2) }

function Find-DockerDataVhdx {
    if ($VhdxPath) {
        if (-not (Test-Path -LiteralPath $VhdxPath)) { throw "нет файла $VhdxPath" }
        return (Get-Item -LiteralPath $VhdxPath)
    }
    $candidates = @(
        'D:\Docker\disk\docker_data.vhdx',
        (Join-Path $env:LOCALAPPDATA 'Docker\wsl\disk\docker_data.vhdx'),
        (Join-Path $env:LOCALAPPDATA 'Docker\wsl\data\docker_data.vhdx')
    )
    foreach ($p in $candidates) {
        if ($p -and (Test-Path -LiteralPath $p)) { return (Get-Item -LiteralPath $p) }
    }
    throw 'не нашёл docker_data.vhdx; передайте -VhdxPath явно (Docker Desktop → Settings → Resources → Disk image location)'
}

function Test-Admin {
    $id = [Security.Principal.WindowsIdentity]::GetCurrent()
    $pr = New-Object Security.Principal.WindowsPrincipal($id)
    return $pr.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
}

function Test-DockerRunning {
    try { return ((docker desktop status 2>$null | Out-String) -match 'Status\s+running') } catch { return $false }
}

function Wait-DockerStopped([int]$TimeoutSec = 120) {
    $deadline = (Get-Date).AddSeconds($TimeoutSec)
    while ((Get-Date) -lt $deadline) {
        if (-not (Test-DockerRunning)) { return $true }
        Start-Sleep -Seconds 2
    }
    return (Test-DockerRunning) -eq $false
}

function Start-DockerIfNeeded {
    if (Test-DockerRunning) { return }
    Write-Host 'запускаю Docker Desktop...'
    docker desktop start | Out-Host
    $deadline = (Get-Date).AddSeconds(180)
    while ((Get-Date) -lt $deadline) {
        if (Test-DockerRunning) { return }
        Start-Sleep -Seconds 3
    }
    Write-Warning 'Docker Desktop не поднялся за 180 с — проверьте его вручную'
}

# --- 0. Права и файл --------------------------------------------------------
$vhdx = Find-DockerDataVhdx
$drive = [IO.Path]::GetPathRoot($vhdx.FullName)
$beforeGB = Get-GB $vhdx.Length
Write-Step 'Диск данных Docker'
Write-Host ("{0}" -f $vhdx.FullName)
Write-Host ("размер vhdx: {0} ГБ; том {1}: свободно {2} ГБ из {3} ГБ" -f `
    $beforeGB, $drive, (Get-GB (Get-PSDrive ($drive.TrimEnd(':\'))).Free), (Get-GB ((Get-PSDrive ($drive.TrimEnd(':\'))).Used + (Get-PSDrive ($drive.TrimEnd(':\'))).Free)))

if ($DryRun) {
    Write-Step 'DryRun'
    Write-Host ("план: fstrim внутри docker-desktop -> docker desktop stop -> diskpart compact vdisk -> {0}" -f `
        ($(if ($KeepStopped) { 'оставить Docker остановленным' } else { 'поднять Docker обратно' })))
    Write-Host ("требуются права администратора: сейчас admin={0}" -f (Test-Admin))
    Write-Host ("ожидаемое освобождение: до {0} ГБ (размер vhdx минус занятое внутри)" -f $beforeGB)
    return
}

if (-not (Test-Admin)) {
    Write-Host ''
    Write-Host 'ОШИБКА: нужны права администратора — diskpart attach/compact без elevation не работает.' -ForegroundColor Red
    Write-Host 'Запустите этот скрипт из PowerShell «Запуск от имени администратора», например:' -ForegroundColor Yellow
    Write-Host ('  Start-Process powershell -Verb RunAs -ArgumentList @(''-NoProfile'',''-ExecutionPolicy'',''Bypass'',''-File'',''{0}'')' -f $PSCommandPath) -ForegroundColor Yellow
    exit 2
}

# --- 1. fstrim: сообщить хосту, какие блоки свободны ------------------------
# Без этого шага compact vdisk почти не освобождает: ext4 смонтирован без
# discard, и VHDX считает удалённые файлы занятыми.
if (-not $SkipFstrim) {
    Write-Step 'fstrim внутри Docker Desktop (сообщаем VHDX о свободных блоках)'
    if (Test-DockerRunning) {
        try {
            wsl -d docker-desktop -- sh -c 'sync; fstrim -v /mnt/docker-desktop-disk' 2>&1 | Out-Host
        } catch {
            Write-Warning ("fstrim не выполнился: {0} — compact может дать меньше эффекта" -f $_.Exception.Message)
        }
    } else {
        Write-Warning 'Docker Desktop не запущен: fstrim пропущен (свободные блоки могли не дойти до VHDX)'
    }
} else {
    Write-Warning '-SkipFstrim: compact vdisk может почти ничего не освободить'
}

# --- 2. Остановить Docker: диск должен быть отключён ------------------------
Write-Step 'Остановка Docker Desktop'
if (Test-DockerRunning) {
    docker desktop stop 2>&1 | Out-Host
    if (-not (Wait-DockerStopped)) {
        throw 'Docker Desktop не остановился за 120 с; сжатие диска невозможно, пока он держит vhdx'
    }
} else {
    Write-Host 'Docker Desktop уже остановлен'
}
# Страховка: WSL-дистрибутив Docker Desktop не должен держать /dev/sdd.
wsl --terminate docker-desktop 2>&1 | Out-Null

# --- 3. compact vdisk -------------------------------------------------------
Write-Step 'compact vdisk (diskpart)'
$scriptPath = Join-Path $env:TEMP ('compact-docker-vhdx-' + [guid]::NewGuid().ToString('N') + '.txt')
$lines = @(
    ('select vdisk file="{0}"' -f $vhdx.FullName),
    'attach vdisk readonly',
    'compact vdisk',
    'detach vdisk',
    'exit'
)
$lines | Set-Content -Encoding ASCII -LiteralPath $scriptPath
$code = 1
try {
    $out = & diskpart /s $scriptPath 2>&1
    $out | Out-Host
    $code = $LASTEXITCODE
} finally {
    Remove-Item -LiteralPath $scriptPath -Force -ErrorAction SilentlyContinue
}
if ($code -ne 0) {
    Write-Host ("diskpart завершился с кодом {0}: сжатие не удалось (диск занят? нет прав?)" -f $code) -ForegroundColor Red
    exit 1
}

$after = Get-Item -LiteralPath $vhdx.FullName
$afterGB = Get-GB $after.Length
$freedGB = [math]::Round($beforeGB - $afterGB, 2)
Write-Step 'Итог'
Write-Host ("vhdx: было {0} ГБ -> стало {1} ГБ; освобождено {2} ГБ; том {3}: свободно {4} ГБ" -f `
    $beforeGB, $afterGB, $freedGB, $drive, (Get-GB (Get-PSDrive ($drive.TrimEnd(':\'))).Free))

# --- 4. Вернуть Docker (стек поднимется своим restart policy) ----------------
if (-not $KeepStopped) {
    Start-DockerIfNeeded
    Write-Host 'Docker Desktop запущен; контейнеры со restart=unless-stopped поднимутся сами.'
}

if ($freedGB -le 0.1) {
    Write-Warning 'Сжатие почти не освободило место. Проверьте: fstrim выполнился ДО остановки Docker? Диск данных не занят другим процессом?'
    exit 3
}
Write-Host ("Готово: освобождено {0} ГБ" -f $freedGB) -ForegroundColor Green
