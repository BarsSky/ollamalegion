# check-docker-disk.ps1 — предполётная проверка места под диск данных Docker Desktop.
#
# ЗАЧЕМ (живой инцидент 2026-11-26). Стенд встал целиком: «Docker Desktop is
# unable to start», движок не поднимался, в логе бэкенда —
#
#   service containerd failed: panic detected in containerd:
#   unexpected fault address 0x… fatal error: fault [signal SIGBUS: bus error]
#   go.etcd.io/bbolt/internal/common.(*Page).FastCheck
#
# Причина — не containerd и не Docker: том с диском данных был занят на 100%
# (`D:` 399.98 ГБ, свободно 0.01 ГБ, из них 123 ГБ — `docker_data.vhdx`).
# bbolt читает свою БД через mmap; когда хост-том не может выделить блок под
# страницу, чтение падает SIGBUS, containerd умирает на старте, движок не
# поднимается. Docker при этом НЕ виноват в «порче» — ему просто негде писать.
#
# Скрипт ничего не удаляет и не «оптимизирует»: он только показывает, где лежит
# диск, сколько свободно на его томе и чем именно занято место внутри Docker.
# Решение (prune/compact/перенос) принимает оператор.
#
# Пороги по умолчанию: предупреждение ниже 10 ГБ, ошибка (exit 1) ниже 3 ГБ —
# на живом инциденте порог был пройден задолго до падения.
#
# Пример: powershell -NoProfile -ExecutionPolicy Bypass -File scripts\check-docker-disk.ps1
[CmdletBinding()]
param(
    [double]$WarnFreeGB = 10,
    [double]$FailFreeGB = 3,
    [string[]]$ExtraVhdxPaths = @()
)

$ErrorActionPreference = 'Stop'

function Get-CandidateVhdx {
    $paths = @()
    $paths += $ExtraVhdxPaths
    if ($env:DOCKER_DESKTOP_DISK) { $paths += $env:DOCKER_DESKTOP_DISK }
    # Исторические/типовые места Docker Desktop (в .env.example описан перенос
    # диска данных в произвольную папку — поэтому кандидатов несколько).
    $paths += 'D:\Docker\disk\docker_data.vhdx'
    $paths += 'D:\Docker\main\ext4.vhdx'
    if ($env:LOCALAPPDATA) {
        $paths += Join-Path $env:LOCALAPPDATA 'Docker\wsl\main\ext4.vhdx'
        $paths += Join-Path $env:LOCALAPPDATA 'Docker\wsl\distro\ext4.vhdx'
    }
    foreach ($p in $paths) {
        if ($p -and (Test-Path -LiteralPath $p)) { Get-Item -LiteralPath $p }
    }
}

Write-Host '== Где Docker держит данные ==' -ForegroundColor Cyan
$vhdx = @(Get-CandidateVhdx)
if ($vhdx.Count -eq 0) {
    Write-Host 'Диски Docker Desktop не найдены в типовых местах.' -ForegroundColor Yellow
    Write-Host 'Передайте путь явно: -ExtraVhdxPaths "E:\путь\docker_data.vhdx"' -ForegroundColor Yellow
}

$byVolume = @{}
foreach ($v in $vhdx) {
    $drive = [System.IO.Path]::GetPathRoot($v.FullName)
    $sizeGB = [math]::Round($v.Length / 1GB, 2)
    Write-Host ("  {0}  {1} ГБ  (изменён {2:yyyy-MM-dd HH:mm})" -f $v.FullName, $sizeGB, $v.LastWriteTime)
    if (-not $byVolume.ContainsKey($drive)) { $byVolume[$drive] = 0 }
    $byVolume[$drive] += $v.Length
}

$exit = 0
Write-Host ''
Write-Host '== Свободное место на томах с дисками Docker ==' -ForegroundColor Cyan
foreach ($drive in ($byVolume.Keys | Sort-Object)) {
    $ps = Get-PSDrive -Name $drive.TrimEnd(':', '\') -ErrorAction SilentlyContinue
    if (-not $ps) { continue }
    $freeGB = [math]::Round($ps.Free / 1GB, 2)
    $usedGB = [math]::Round($ps.Used / 1GB, 2)
    $vhdxGB = [math]::Round($byVolume[$drive] / 1GB, 2)
    $color = 'Green'
    if ($freeGB -lt $FailFreeGB) { $color = 'Red'; $exit = 1 }
    elseif ($freeGB -lt $WarnFreeGB) { $color = 'Yellow' }
    Write-Host ("  {0} свободно {1} ГБ из {2} ГБ (занято {3} ГБ, из них под диски Docker {4} ГБ)" `
            -f $drive, $freeGB, ($freeGB + $usedGB), $usedGB, $vhdxGB) -ForegroundColor $color
}

Write-Host ''
Write-Host '== Что занимает место внутри Docker (если движок жив) ==' -ForegroundColor Cyan
$engineUp = $false
try {
    $null = & docker version --format '{{.Server.Version}}' 2>&1
    $engineUp = ($LASTEXITCODE -eq 0)
} catch { $engineUp = $false }
if ($engineUp) {
    & docker system df
    Write-Host ''
    Write-Host 'Освободить место без потери нужных образов:' -ForegroundColor Cyan
    Write-Host '  docker builder prune -f                      # кеш сборки (обычно самый большой)'
    Write-Host '  docker image prune -a --filter "until=168h"  # образы без контейнеров старше недели'
    Write-Host '  docker system df -v                          # подробно: что именно раздулось'
    Write-Host 'Сжать сам файл диска (освобождает место хоста) — только при остановленном Docker:' `
        -ForegroundColor Yellow
    Write-Host '  diskpart: select vdisk file="<путь>" / attach vdisk readonly / compact vdisk / detach vdisk'
} else {
    Write-Host 'Движок Docker не отвечает: место внутри посчитать нечем.' -ForegroundColor Yellow
    Write-Host 'Если движок не поднимается — смотрите %LOCALAPPDATA%\Docker\log\host\com.docker.backend.exe.log*' -ForegroundColor Yellow
    Write-Host 'Признак именно этой причины: «SIGBUS» + «bbolt» + «containerd failed» и 0 свободных ГБ выше.' -ForegroundColor Yellow
}

Write-Host ''
if ($exit -ne 0) {
    Write-Host ("ИТОГ: свободного места меньше {0} ГБ — движок упадёт так же, как 2026-11-26." -f $FailFreeGB) -ForegroundColor Red
    Write-Host 'Сначала освободите место, только потом запускайте Docker/сборку.' -ForegroundColor Red
} else {
    Write-Host 'ИТОГ: места достаточно для запуска и сборки.' -ForegroundColor Green
}
exit $exit
