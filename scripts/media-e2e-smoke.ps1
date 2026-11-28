#Requires -Version 5.1
# =============================================================================
# media-e2e-smoke.ps1 — живой прогон костяка медиа-воркера БЕЗ Docker и БЕЗ GPU.
# =============================================================================
# ЧТО ДЕЛАЕТ. Собирает cmd/mediaworker, поднимает его отдельным процессом на
# свободном порту и прогоняет контракт: health, capabilities, авторизация,
# создание задания, прогресс, артефакт WAV/GLB, отмена.
#
# ЗАЧЕМ ОТДЕЛЬНЫЙ СКРИПТ, А НЕ СТЕНД. Стенд (docker-stack-smoke.ps1) трогать
# нельзя: идёт параллельная разработка, и его порты 18080-18095 заняты. Здесь
# свой порт (по умолчанию 18096), свой временный каталог, свой процесс — и всё
# гасится в finally.
#
# ЗАПУСК (Windows PowerShell 5.1 или 7):
#   powershell -ExecutionPolicy Bypass -File scripts\media-e2e-smoke.ps1
#   powershell -ExecutionPolicy Bypass -File scripts\media-e2e-smoke.ps1 -SkipBuild -Port 18110
# =============================================================================
[CmdletBinding()]
param(
    [int]$Port = 18096,
    [switch]$SkipBuild,
    [string]$Token = 'smoke-token',
    [string]$WorkDir = ''
)

$ErrorActionPreference = 'Stop'
$script:failed = 0
$script:passed = 0
$root = Split-Path -Parent $PSScriptRoot

if ([string]::IsNullOrWhiteSpace($WorkDir)) {
    $WorkDir = Join-Path $env:TEMP ("ol-media-smoke-" + $PID)
}
$artDir = Join-Path $WorkDir 'artifacts'
$exe = Join-Path $WorkDir 'mediaworker.exe'
$outLog = Join-Path $WorkDir 'worker.out.log'
$errLog = Join-Path $WorkDir 'worker.err.log'
New-Item -ItemType Directory -Force -Path $WorkDir, $artDir | Out-Null

function Check([string]$Name, [bool]$Ok, [string]$Detail = '') {
    if ($Ok) {
        $script:passed++
        Write-Host ("  PASS  {0} {1}" -f $Name, $Detail) -ForegroundColor Green
    } else {
        $script:failed++
        Write-Host ("  FAIL  {0} {1}" -f $Name, $Detail) -ForegroundColor Red
    }
}

# Invoke-Http — HttpWebRequest, а не Invoke-WebRequest: в PS 5.1 нет
# -SkipHttpErrorCheck, и 401/429 приходят исключением, а нам нужны КОДЫ.
function Invoke-Http {
    param(
        [string]$Method = 'GET',
        [string]$Url,
        [hashtable]$Headers = @{},
        [string]$Body = '',
        [int]$TimeoutMs = 15000
    )
    $req = [System.Net.HttpWebRequest]::Create($Url)
    $req.Method = $Method
    $req.Timeout = $TimeoutMs
    $req.ReadWriteTimeout = $TimeoutMs
    foreach ($k in $Headers.Keys) { $req.Headers.Add($k, $Headers[$k]) }
    if ($Body) {
        $req.ContentType = 'application/json'
        $bytes = [Text.Encoding]::UTF8.GetBytes($Body)
        $req.ContentLength = $bytes.Length
        $s = $req.GetRequestStream(); $s.Write($bytes, 0, $bytes.Length); $s.Close()
    }
    try {
        try { $resp = $req.GetResponse() }
        catch [System.Net.WebException] { $resp = $_.Exception.Response }
        if (-not $resp) { return @{ Status = -1; Body = '' } }
        $sr = New-Object System.IO.StreamReader($resp.GetResponseStream())
        $text = $sr.ReadToEnd(); $sr.Close()
        $status = [int]$resp.StatusCode
        $resp.Close()
        return @{ Status = $status; Body = $text }
    } catch {
        return @{ Status = -1; Body = ''; Error = $_.Exception.Message }
    }
}

function Get-FreePort([int]$Desired) {
    for ($p = $Desired; $p -lt ($Desired + 40); $p++) {
        $hit = netstat -ano | Select-String ":$p\s" | Select-String 'LISTENING'
        if (-not $hit) { return $p }
    }
    throw "нет свободного порта начиная с $Desired"
}

function Wait-Health([int]$Port, [int]$TimeoutSec = 20) {
    $deadline = (Get-Date).AddSeconds($TimeoutSec)
    while ((Get-Date) -lt $deadline) {
        $r = Invoke-Http -Url "http://127.0.0.1:$Port/health" -TimeoutMs 2000
        if ($r.Status -eq 200) { return $true }
        Start-Sleep -Milliseconds 200
    }
    return $false
}

function Save-File([string]$Url, [hashtable]$Headers, [string]$Path) {
    $wc = New-Object System.Net.WebClient
    foreach ($k in $Headers.Keys) { $wc.Headers.Add($k, $Headers[$k]) }
    $wc.DownloadFile($Url, $Path)
    $wc.Dispose()
}

$headers = @{ 'X-API-Token' = $Token }
$proc = $null

try {
    $Port = Get-FreePort $Port
    $base = "http://127.0.0.1:$Port"
    Write-Host "=== media-e2e-smoke: порт $Port, каталог $WorkDir ===" -ForegroundColor Cyan

    if (-not $SkipBuild) {
        Write-Host '--- build ---'
        Push-Location $root
        try {
            & go build -o $exe ./cmd/mediaworker 2>&1 | Write-Host
            if ($LASTEXITCODE -ne 0) { throw "сборка mediaworker упала (exit $LASTEXITCODE)" }
        } finally { Pop-Location }
    }
    if (-not (Test-Path -LiteralPath $exe)) { throw "нет бинаря: $exe (запустите без -SkipBuild)" }

    $env:MEDIA_API_TOKEN = $Token
    $proc = Start-Process -FilePath $exe -PassThru -WindowStyle Hidden `
        -ArgumentList @('-port', $Port, '-artifacts-dir', $artDir, '-mock-steps', '3', '-mock-delay-ms', '20') `
        -RedirectStandardOutput $outLog -RedirectStandardError $errLog
    if (-not (Wait-Health $Port)) { throw "воркер не поднялся: см. $errLog" }

    $r = Invoke-Http -Url "$base/health"
    Check 'S1 health 200' ($r.Status -eq 200) "(HTTP $($r.Status))"

    $r = Invoke-Http -Url "$base/api/media/capabilities" -Headers $headers
    $caps = $r.Body | ConvertFrom-Json
    Check 'S2 capabilities' ($r.Status -eq 200 -and $caps.surface -eq '/api/media') "surface=$($caps.surface)"

    $r = Invoke-Http -Url "$base/api/media/capabilities"
    Check 'S3 без токена 401' ($r.Status -eq 401) "(HTTP $($r.Status))"

    $r = Invoke-Http -Method POST -Url "$base/api/media/jobs" -Headers $headers -Body '{"model":"mock-audio","format":"wav","steps":3}'
    $job = $r.Body | ConvertFrom-Json
    Check 'S4 POST job 202' ($r.Status -eq 202 -and $job.id) "id=$($job.id)"

    $deadline = (Get-Date).AddSeconds(20)
    do {
        Start-Sleep -Milliseconds 100
        $j = ((Invoke-Http -Url "$base/api/media/jobs/$($job.id)" -Headers $headers).Body | ConvertFrom-Json)
    } while (($j.state -notin @('completed', 'failed', 'canceled')) -and ((Get-Date) -lt $deadline))
    Check 'S5 задание completed' ($j.state -eq 'completed') "state=$($j.state) progress=$($j.progress)"

    $wavPath = Join-Path $WorkDir 'out.wav'
    Save-File "$base/api/media/artifacts/$($job.id)/output.wav" $headers $wavPath
    $bytes = [IO.File]::ReadAllBytes($wavPath)
    $magic = if ($bytes.Length -ge 4) { [Text.Encoding]::ASCII.GetString($bytes, 0, 4) } else { '' }
    Check 'S6 артефакт WAV' ($magic -eq 'RIFF') "magic=$magic size=$($bytes.Length)"

    $r = Invoke-Http -Method POST -Url "$base/api/media/jobs" -Headers $headers -Body '{"model":"mock-mesh","format":"glb","steps":3}'
    $glbJob = $r.Body | ConvertFrom-Json
    $deadline = (Get-Date).AddSeconds(20)
    do {
        Start-Sleep -Milliseconds 100
        $gj = ((Invoke-Http -Url "$base/api/media/jobs/$($glbJob.id)" -Headers $headers).Body | ConvertFrom-Json)
    } while (($gj.state -notin @('completed', 'failed', 'canceled')) -and ((Get-Date) -lt $deadline))
    Check 'S7 задание GLB completed' ($gj.state -eq 'completed') "state=$($gj.state)"

    $glbPath = Join-Path $WorkDir 'out.glb'
    Save-File "$base/api/media/artifacts/$($glbJob.id)/output.glb" $headers $glbPath
    $gb = [IO.File]::ReadAllBytes($glbPath)
    $gmagic = if ($gb.Length -ge 4) { [Text.Encoding]::ASCII.GetString($gb, 0, 4) } else { '' }
    Check 'S8 артефакт GLB' ($gmagic -eq 'glTF') "magic=$gmagic size=$($gb.Length)"

    # Отмена: заведомо длинное задание (200 шагов × 20 мс = 4 с).
    $r = Invoke-Http -Method POST -Url "$base/api/media/jobs" -Headers $headers -Body '{"format":"wav","steps":200}'
    $longJob = $r.Body | ConvertFrom-Json
    Start-Sleep -Milliseconds 300
    $r = Invoke-Http -Method DELETE -Url "$base/api/media/jobs/$($longJob.id)" -Headers $headers
    Check 'S9 DELETE running 200' ($r.Status -eq 200) "(HTTP $($r.Status))"
    $deadline = (Get-Date).AddSeconds(10)
    do {
        Start-Sleep -Milliseconds 100
        $lj = ((Invoke-Http -Url "$base/api/media/jobs/$($longJob.id)" -Headers $headers).Body | ConvertFrom-Json)
    } while (($lj.state -ne 'canceled') -and ((Get-Date) -lt $deadline))
    Check 'S10 задание canceled' ($lj.state -eq 'canceled') "state=$($lj.state)"
} finally {
    if ($proc -and -not $proc.HasExited) {
        Stop-Process -Id $proc.Id -Force -ErrorAction SilentlyContinue
    }
    Remove-Item Env:MEDIA_API_TOKEN -ErrorAction SilentlyContinue
}

Write-Host ''
Write-Host ("ИТОГО: PASS={0} FAIL={1}" -f $script:passed, $script:failed) -ForegroundColor Cyan
if ($script:failed -gt 0) {
    Write-Host "лог воркера: $errLog" -ForegroundColor Yellow
    exit 1
}
exit 0
