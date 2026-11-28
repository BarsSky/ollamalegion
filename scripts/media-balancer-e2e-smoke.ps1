#Requires -Version 5.1
# =============================================================================
# media-balancer-e2e-smoke.ps1 — сквозная проверка ИНТЕГРАЦИИ media_gen:
# mediaworker → саморегистрация в балансере → /v1/media/* через балансер.
# =============================================================================
# ЧТО ПРОВЕРЯЕТСЯ (без Docker, без GPU, без живого стенда):
#   M1 балансер (env-only конфиг) поднимает API;
#   M2 mediaworker сам регистрируется как бэкенд типа media_gen;
#   M3 балансер видит его здоровым и отдаёт mediaPort в /api/v1/backends;
#   M4 POST /v1/media/jobs через прокси-порт → 202 (поверхность клиента);
#   M5 задание доходит до completed через балансер;
#   M6 артефакт через балансер — валидный WAV;
#   M7 без токена воркер отвечает 401 (заголовки не теряются в прокси);
#   M8 /api/media/* (нативный путь) тоже маршрутизируется.
#
# ПОЧЕМУ СВОИ ПОРТЫ И СВОЙ state: стенд (18080-18095) и его тесты не трогаем;
# всё убивается в finally.
#
# ЗАПУСК:
#   powershell -ExecutionPolicy Bypass -File scripts\media-balancer-e2e-smoke.ps1
# =============================================================================
[CmdletBinding()]
param(
    [switch]$SkipBuild,
    [string]$Token = 'media-e2e-token',
    [string]$WorkDir = ''
)

$ErrorActionPreference = 'Stop'
$script:failed = 0
$script:passed = 0
$root = Split-Path -Parent $PSScriptRoot
if ([string]::IsNullOrWhiteSpace($WorkDir)) {
    $WorkDir = Join-Path $env:TEMP ("ol-media-balancer-" + $PID)
}
New-Item -ItemType Directory -Force -Path $WorkDir | Out-Null

$balancerExe = Join-Path $WorkDir 'balancer-stub.exe'
$workerExe = Join-Path $WorkDir 'mediaworker.exe'
$balOut = Join-Path $WorkDir 'balancer.out.log'
$balErr = Join-Path $WorkDir 'balancer.err.log'
$workOut = Join-Path $WorkDir 'worker.out.log'
$workErr = Join-Path $WorkDir 'worker.err.log'
$statePath = Join-Path $WorkDir 'state.json'
$artDir = Join-Path $WorkDir 'artifacts'

function Check([string]$Name, [bool]$Ok, [string]$Detail = '') {
    if ($Ok) {
        $script:passed++
        Write-Host ("  PASS  {0} {1}" -f $Name, $Detail) -ForegroundColor Green
    } else {
        $script:failed++
        Write-Host ("  FAIL  {0} {1}" -f $Name, $Detail) -ForegroundColor Red
    }
}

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
    for ($p = $Desired; $p -lt ($Desired + 60); $p++) {
        $hit = netstat -ano | Select-String ":$p\s" | Select-String 'LISTENING'
        if (-not $hit) { return $p }
    }
    throw "нет свободного порта начиная с $Desired"
}

function Wait-Health([string]$Url, [int]$TimeoutSec = 20) {
    $deadline = (Get-Date).AddSeconds($TimeoutSec)
    while ((Get-Date) -lt $deadline) {
        $r = Invoke-Http -Url $Url -TimeoutMs 2000
        if ($r.Status -eq 200) { return $true }
        Start-Sleep -Milliseconds 200
    }
    return $false
}

$balProc = $null
$workerProc = $null
try {
    $LbPort = Get-FreePort 18120
    $LbApiPort = Get-FreePort ($LbPort + 1)
    $WorkerPort = Get-FreePort ($LbPort + 2)
    $LbOpenAiPort = Get-FreePort ($LbPort + 3)
    $api = "http://127.0.0.1:$LbApiPort"
    $proxy = "http://127.0.0.1:$LbPort"
    Write-Host "=== media-balancer-e2e: proxy=$LbPort api=$LbApiPort worker=$WorkerPort ===" -ForegroundColor Cyan

    if (-not $SkipBuild) {
        Write-Host '--- build ---'
        Push-Location $root
        try {
            & go build -tags llama_stub -o $balancerExe ./cmd/balancer 2>&1 | Write-Host
            if ($LASTEXITCODE -ne 0) { throw "сборка balancer упала (exit $LASTEXITCODE)" }
            & go build -o $workerExe ./cmd/mediaworker 2>&1 | Write-Host
            if ($LASTEXITCODE -ne 0) { throw "сборка mediaworker упала (exit $LASTEXITCODE)" }
        } finally { Pop-Location }
    }

    # --- балансер: env-only конфиг, без авторизации (как в image-e2e-smoke) ---
    $env:LB_HOST = '127.0.0.1'
    $env:LB_PORT = "$LbPort"
    $env:LB_API_PORT = "$LbApiPort"
    $env:LB_OPENAI_PORT = "$LbOpenAiPort"
    $env:LB_STATE_PATH = $statePath
    $env:LB_DATA_DIR = (Join-Path $WorkDir 'data')
    $env:AUTH_ENABLED = 'false'
    $env:LB_ALLOW_ENV_FALLBACK = 'true'
    # Токен воркера нужен и балансеру: админ-поверхность /api/v1/media/*
    # подставляет его сама (mediaWorkerAPIToken: MEDIA_API_TOKEN → CPPWORKER_API_TOKEN).
    $env:MEDIA_API_TOKEN = $Token
    $balProc = Start-Process -FilePath $balancerExe -PassThru -NoNewWindow -WorkingDirectory $root `
        -ArgumentList @('-config', (Join-Path $WorkDir 'no-config.json')) `
        -RedirectStandardOutput $balOut -RedirectStandardError $balErr

    $up = $false
    for ($i = 0; $i -lt 50; $i++) {
        Start-Sleep -Milliseconds 300
        if ($balProc.HasExited) { break }
        if ((Invoke-Http -Url "$api/api/v1/ping" -TimeoutMs 2000).Status -gt 0) { $up = $true; break }
    }
    Check 'M1 балансер API поднялся' $up "proxy=$LbPort api=$LbApiPort"
    if (-not $up) { throw "балансер не поднялся: см. $balErr" }

    # --- mediaworker с саморегистрацией ---
    $env:MEDIA_API_TOKEN = $Token
    $env:MEDIA_BALANCER_URL = $api
    $env:MEDIA_BALANCER_TOKEN = $Token
    $env:MEDIA_BACKEND_ID = 'media-e2e'
    $env:MEDIA_ADVERTISE_HOST = '127.0.0.1'
    $env:MEDIA_PORT = "$WorkerPort"
    $workerProc = Start-Process -FilePath $workerExe -PassThru -NoNewWindow `
        -ArgumentList @('-port', $WorkerPort, '-artifacts-dir', $artDir, '-mock-steps', '3', '-mock-delay-ms', '20') `
        -RedirectStandardOutput $workOut -RedirectStandardError $workErr
    Check 'M1b mediaworker /health' (Wait-Health "http://127.0.0.1:$WorkerPort/health") "(port $WorkerPort)"

    # --- M2/M3: регистрация и здоровье ---
    $headers = @{ 'X-API-Token' = $Token }
    $registered = $false
    $healthy = $false
    $backend = $null
    $deadline = (Get-Date).AddSeconds(30)
    while ((Get-Date) -lt $deadline) {
        $r = Invoke-Http -Url "$api/api/v1/backends?includeUnhealthy=true"
        $j = $null
        try { $j = $r.Body | ConvertFrom-Json } catch { }
        if ($j) {
            $backend = @($j.backends | Where-Object { $_.id -eq 'media-e2e' })[0]
            if ($backend) {
                $registered = $true
                if ($backend.status -eq 'healthy') { $healthy = $true; break }
            }
        }
        Start-Sleep -Milliseconds 500
    }
    Check 'M2 саморегистрация media_gen' $registered "id=media-e2e"
    Check 'M3 бэкенд healthy + mediaPort' ($healthy -and $backend.mediaPort -eq $WorkerPort) "status=$($backend.status) mediaPort=$($backend.mediaPort)"

    # --- M4/M5: задание через прокси-порт ---
    $r = Invoke-Http -Method POST -Url "$proxy/v1/media/jobs" -Headers $headers -Body '{"model":"mock-audio","format":"wav","steps":3}'
    $job = $null
    try { $job = $r.Body | ConvertFrom-Json } catch { }
    Check 'M4 POST /v1/media/jobs → 202' ($r.Status -eq 202 -and $job.id) "http=$($r.Status) id=$($job.id)"

    $j = $null
    $deadline = (Get-Date).AddSeconds(20)
    while ((Get-Date) -lt $deadline) {
        Start-Sleep -Milliseconds 100
        $jr = Invoke-Http -Url "$proxy/v1/media/jobs/$($job.id)" -Headers $headers
        try { $j = $jr.Body | ConvertFrom-Json } catch { }
        if ($j -and $j.state -in @('completed', 'failed', 'canceled')) { break }
    }
    Check 'M5 задание completed через балансер' ($j.state -eq 'completed') "state=$($j.state) progress=$($j.progress)"

    # --- M6: артефакт через балансер ---
    $wav = Join-Path $WorkDir 'via-balancer.wav'
    $wc = New-Object System.Net.WebClient
    $wc.Headers.Add('X-API-Token', $Token)
    $wc.DownloadFile("$proxy/v1/media/artifacts/$($job.id)/output.wav", $wav)
    $wc.Dispose()
    $bytes = [IO.File]::ReadAllBytes($wav)
    $magic = if ($bytes.Length -ge 4) { [Text.Encoding]::ASCII.GetString($bytes, 0, 4) } else { '' }
    Check 'M6 артефакт WAV через балансер' ($magic -eq 'RIFF') "magic=$magic size=$($bytes.Length)"

    # --- M7: 401 без токена (воркер, заголовки доходят) ---
    $r = Invoke-Http -Method POST -Url "$proxy/v1/media/jobs" -Body '{"format":"wav","steps":1}'
    Check 'M7 без токена 401 через прокси' ($r.Status -eq 401) "(HTTP $($r.Status))"

    # --- M8: нативный путь /api/media/* ---
    $r = Invoke-Http -Url "$proxy/api/media/capabilities" -Headers $headers
    $caps = $null
    try { $caps = $r.Body | ConvertFrom-Json } catch { }
    Check 'M8 /api/media/* маршрутизируется' ($r.Status -eq 200 -and $caps.surface -eq '/api/media') "http=$($r.Status)"

    # --- M9-M12: админ-поверхность WebUI (/api/v1/media/*) ---
    # Браузер ходит сессией, токена воркера в нём нет: балансер подставляет
    # токен сам (MEDIA_API_TOKEN из окружения процесса).
    $r = Invoke-Http -Url "$api/api/v1/media/backends"
    $mb = $null
    try { $mb = $r.Body | ConvertFrom-Json } catch { }
    $hasMedia = @($mb.backends | Where-Object { $_.id -eq 'media-e2e' }).Count -gt 0
    Check 'M9 GET /api/v1/media/backends' ($r.Status -eq 200 -and $hasMedia) "http=$($r.Status) total=$($mb.total)"

    $r = Invoke-Http -Method POST -Url "$api/api/v1/media/jobs?backend=media-e2e" -Body '{"model":"mock-audio","format":"wav","steps":2}'
    $aj = $null
    try { $aj = $r.Body | ConvertFrom-Json } catch { }
    Check 'M10 POST /api/v1/media/jobs' ($r.Status -eq 202 -and $aj.id) "http=$($r.Status) id=$($aj.id)"

    $ajState = $null
    $deadline = (Get-Date).AddSeconds(20)
    while ((Get-Date) -lt $deadline) {
        Start-Sleep -Milliseconds 100
        $jr = Invoke-Http -Url "$api/api/v1/media/jobs/$($aj.id)?backend=media-e2e"
        $ajState = $null
        try { $ajState = $jr.Body | ConvertFrom-Json } catch { }
        if ($ajState -and $ajState.state -in @('completed', 'failed', 'canceled')) { break }
    }
    Check 'M11 статус через админ-API' ($ajState.state -eq 'completed') "state=$($ajState.state)"

    $wav2 = Join-Path $WorkDir 'via-admin.wav'
    $wc2 = New-Object System.Net.WebClient
    $wc2.DownloadFile("$api/api/v1/media/artifacts/$($aj.id)/output.wav?backend=media-e2e", $wav2)
    $wc2.Dispose()
    $bytes2 = [IO.File]::ReadAllBytes($wav2)
    $magic2 = if ($bytes2.Length -ge 4) { [Text.Encoding]::ASCII.GetString($bytes2, 0, 4) } else { '' }
    Check 'M12 артефакт через админ-API' ($magic2 -eq 'RIFF') "magic=$magic2 size=$($bytes2.Length)"

    # --- M13-M15: счётчики медиа в общих эндпоинтах состояния (R-Media) ---
    # ЗАЧЕМ ЖИВАЯ ПРОВЕРКА, А НЕ ТОЛЬКО ЮНИТ. Юнит фиксирует, что блок есть; этот
    # сквозной сценарий доказывает, что счётчики РАСТУТ от реальных запросов
    # (M4/M10 их насчитали) и что /api/v1/metrics и /api/v1/cluster отдают ОДИН
    # снимок, а не две независимые копии, которые разъедутся на первом же
    # рефакторе.
    $met = $null
    $mreq = $null
    $mr = Invoke-Http -Url "$api/api/v1/metrics"
    try { $met = $mr.Body | ConvertFrom-Json } catch { }
    if ($met -and $met.media) { $mreq = $met.media.requests }
    Check 'M13 /api/v1/metrics → media.requests растут' `
        ($mr.Status -eq 200 -and $mreq -and $mreq.total -ge 2 -and $mreq.ok -ge 2 -and $null -ne $mreq.rejected) `
        "total=$($mreq.total) ok=$($mreq.ok) failed=$($mreq.failed) rejected=$($mreq.rejected)"

    $mgate = $null
    if ($met -and $met.media) { $mgate = $met.media.gate }
    Check 'M14 /api/v1/metrics → политика гейта' `
        ($mgate -and $mgate.headroomMb -gt 0 -and $null -ne $mgate.gateDisabled -and $null -ne $mgate.activeGpuLocks) `
        "headroom=$($mgate.headroomMb) disabled=$($mgate.gateDisabled) locks=$($mgate.activeGpuLocks)"

    $cl = $null
    $node = $null
    $cr = Invoke-Http -Url "$api/api/v1/cluster"
    try { $cl = $cr.Body | ConvertFrom-Json } catch { }
    if ($cl) { $node = $cl.media }
    # Снимок один: total в кластере обязан совпасть с только что прочитанным.
    # Между двумя вызовами медиа-запросов не было (идёт опрос /health и
    # админ-API), поэтому расхождение = две копии счётчика.
    Check 'M15 /api/v1/cluster → узел media = метрикам' `
        ($cr.Status -eq 200 -and $node -and $node.backends -ge 1 -and
         $node.requests.total -eq $mreq.total) `
        "backends=$($node.backends) cluster.total=$($node.requests.total) metrics.total=$($mreq.total)"

    # --- M16: то, что читает ФОРМА страницы «Медиа» (R-Media, выбор модели) ---
    # webui/tests/media-page-models.test.js проверяет разбор, но не сервер: список
    # движков, статусы и форматы моделей приходят именно отсюда. Расхождение
    # (переименовали поле) не покраснит ни Go-тесты, ни e2e заданий — только
    # страница, где список моделей молча станет пустым.
    $capRes = Invoke-Http -Url "$api/api/v1/media/capabilities?backend=media-e2e"
    $capData = $null
    try { $capData = $capRes.Body | ConvertFrom-Json } catch { }
    $capEng = @($capData.engines)[0]
    $capModel = @($capEng.models)[0]
    Check 'M16 /api/v1/media/capabilities → движки/модели/форматы для формы' `
        ($capRes.Status -eq 200 -and $capEng.id -and $capEng.status -and
         $capModel.id -and ($capModel.formats -contains 'wav')) `
        "engine=$($capEng.id) status=$($capEng.status) model=$($capModel.id) formats=$(@($capModel.formats) -join '+')"

    # --- M17: живая проба движков (её читает та же форма) ---
    # capabilities знает только «объявлен/выключен»; проба добавляет «включён, но
    # не отвечает». Ручка синхронная (2 с на движок), поэтому проверяется один
    # раз, а не на каждом тике страницы.
    $engRes = Invoke-Http -Url "$api/api/v1/media/engines?backend=media-e2e"
    $engData = $null
    try { $engData = $engRes.Body | ConvertFrom-Json } catch { }
    $engFirst = @($engData.engines)[0]
    Check 'M17 /api/v1/media/engines → живая проба движков' `
        ($engRes.Status -eq 200 -and $engFirst.id -and $engFirst.status -and $engData.total -ge 1) `
        "engine=$($engFirst.id) status=$($engFirst.status) total=$($engData.total)"
} finally {
    foreach ($p in @($workerProc, $balProc)) {
        if ($p -and -not $p.HasExited) { Stop-Process -Id $p.Id -Force -ErrorAction SilentlyContinue }
    }
    foreach ($n in 'LB_HOST', 'LB_PORT', 'LB_API_PORT', 'LB_OPENAI_PORT', 'LB_STATE_PATH', 'LB_DATA_DIR',
        'AUTH_ENABLED', 'LB_ALLOW_ENV_FALLBACK', 'MEDIA_API_TOKEN', 'MEDIA_BALANCER_URL',
        'MEDIA_BALANCER_TOKEN', 'MEDIA_BACKEND_ID', 'MEDIA_ADVERTISE_HOST', 'MEDIA_PORT') {
        Remove-Item -Path "env:$n" -ErrorAction SilentlyContinue
    }
}

Write-Host ''
Write-Host ("ИТОГО: PASS={0} FAIL={1}" -f $script:passed, $script:failed) -ForegroundColor Cyan
if ($script:failed -gt 0) {
    Write-Host "логи: $balErr / $workErr" -ForegroundColor Yellow
    exit 1
}
exit 0
