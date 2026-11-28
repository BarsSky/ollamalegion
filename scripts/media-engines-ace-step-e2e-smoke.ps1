#Requires -Version 5.1
# =============================================================================
# media-engines-ace-step-e2e-smoke.ps1 — контракт ACE-Step-моста без GPU и весов.
# =============================================================================
# ЧТО ПРОВЕРЯЕТСЯ. Весь путь «воркер → мост → REST API ACE-Step», где роль
# ACE-Step играет фейковый апстрим (tools/mock-ace-step-api), отвечающий ровно по
# контракту ACE-Step (`docs/en/API.md`):
#
#     mediaworker ──http_json──► tools/ace-step-bridge ──REST──► mock ACE-Step API
#
# ЗАЧЕМ ОТДЕЛЬНЫЙ СЦЕНАРИЙ. media-engines-e2e-smoke.ps1 проверяет адаптер на
# движке, который УЖЕ говорит нашим протоколом. Здесь проверяется ПЕРЕВОД между
# двумя разными контрактами — и именно он ломается молча:
#   * формат: наш `format=wav` должен стать `audio_format=wav` (у ACE-Step
#     дефолт mp3 — без перевода клиент получил бы не тот файл с тем же кодом 200);
#   * `steps` → `inference_steps`, `durationSec` → `audio_duration`, `seed` →
#     `use_random_seed=false` + `seed`;
#   * файл приходит ССЫЛКОЙ (/v1/audio?path=…), а не на диске: мост обязан
#     скачать его и положить в каталог задания, иначе воркер вернёт «не создал
#     артефакт»;
#   * прогресса у ACE-Step нет: мост строит оценку по avg_job_seconds, а 100 %
#     приходит только с реальным done;
#   * отмена в полёте невозможна (cancelGenerating=false): клиенту обещана только
#     отмена в очереди, и это видно в capabilities.
#
# БЕЗ GPU, БЕЗ ВЕСОВ, БЕЗ DOCKER. Нужен только Python 3.8+ и Go.
#
# ЗАПУСК:
#   powershell -ExecutionPolicy Bypass -File scripts\media-engines-ace-step-e2e-smoke.ps1
#   powershell -ExecutionPolicy Bypass -File scripts\media-engines-ace-step-e2e-smoke.ps1 -SkipBuild
# =============================================================================
[CmdletBinding()]
param(
    [string]$BridgeToken = 'ace-bridge-token',
    [string]$UpstreamKey = 'ace-upstream-key',
    [string]$WorkDir = '',
    [string]$Python = '',
    [switch]$SkipBuild
)

$ErrorActionPreference = 'Stop'
$script:failed = 0
$script:passed = 0
$root = Split-Path -Parent $PSScriptRoot

if ([string]::IsNullOrWhiteSpace($WorkDir)) {
    $WorkDir = Join-Path $env:TEMP ("ol-ace-step-e2e-" + $PID)
}
$artDir = Join-Path $WorkDir 'artifacts'
$catalogPath = Join-Path $WorkDir 'catalog.json'
$workerExe = Join-Path $WorkDir 'mediaworker.exe'
$workerOut = Join-Path $WorkDir 'worker.out.log'
$workerErr = Join-Path $WorkDir 'worker.err.log'
$apiOut = Join-Path $WorkDir 'upstream.out.log'
$apiErr = Join-Path $WorkDir 'upstream.err.log'
$bridgeOut = Join-Path $WorkDir 'bridge.out.log'
$bridgeErr = Join-Path $WorkDir 'bridge.err.log'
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

# Invoke-Http — HttpWebRequest: в PS 5.1 нет -SkipHttpErrorCheck, а 400/501 —
# проверяемый контракт, а не сбой.
function Invoke-Http {
    param(
        [string]$Method = 'GET',
        [string]$Url,
        [hashtable]$Headers = @{},
        [string]$Body = '',
        [int]$TimeoutMs = 60000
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

function Wait-Health([int]$Port, [int]$TimeoutSec = 25) {
    $deadline = (Get-Date).AddSeconds($TimeoutSec)
    while ((Get-Date) -lt $deadline) {
        $r = Invoke-Http -Url "http://127.0.0.1:$Port/health" -TimeoutMs 2500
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

function Wait-State([string]$Url, [hashtable]$Headers, [string]$State, [int]$TimeoutSec = 40) {
    $deadline = (Get-Date).AddSeconds($TimeoutSec)
    $job = $null
    while ((Get-Date) -lt $deadline) {
        Start-Sleep -Milliseconds 150
        $job = ((Invoke-Http -Url $Url -Headers $Headers).Body | ConvertFrom-Json)
        if ($job.state -eq $State) { return $job }
    }
    return $job
}

function Magic-Of([string]$Path) {
    if (-not (Test-Path -LiteralPath $Path)) { return '' }
    $bytes = [IO.File]::ReadAllBytes($Path)
    if ($bytes.Length -lt 4) { return '' }
    return [Text.Encoding]::ASCII.GetString($bytes, 0, 4)
}

# --- поиск python ----------------------------------------------------------
$pyExe = $Python
$pyPrefix = @()
if (-not $pyExe) {
    $cmd = Get-Command python -ErrorAction SilentlyContinue
    if ($cmd) { $pyExe = $cmd.Source } else {
        $py = Get-Command py -ErrorAction SilentlyContinue
        if ($py) { $pyExe = $py.Source; $pyPrefix = @('-3') }
    }
}
if (-not $pyExe) {
    throw "не найден python: мост и фейковый ACE-Step API написаны на Python 3.8+ (укажите -Python <путь>)"
}

$headers = @{ 'X-API-Token' = $BridgeToken }
$workerProc = $null
$bridgeProc = $null
$apiProc = $null
$script:ok = $false

try {
    $apiPort = Get-FreePort 18190
    $bridgePort = Get-FreePort ($apiPort + 1)
    $workerPort = Get-FreePort ($bridgePort + 1)
    $apiBase = "http://127.0.0.1:$apiPort"
    $bridgeBase = "http://127.0.0.1:$bridgePort"
    $base = "http://127.0.0.1:$workerPort"
    Write-Host "=== ace-step-e2e: worker=$workerPort bridge=$bridgePort upstream=$apiPort ===" -ForegroundColor Cyan

    if (-not $SkipBuild) {
        Write-Host '--- build ---'
        Push-Location $root
        try {
            & go build -o $workerExe ./cmd/mediaworker 2>&1 | Write-Host
            if ($LASTEXITCODE -ne 0) { throw "сборка mediaworker упала (exit $LASTEXITCODE)" }
        } finally { Pop-Location }
    }
    if (-not (Test-Path -LiteralPath $workerExe)) {
        throw "нет бинаря воркера: $workerExe (запустите без -SkipBuild)"
    }

    # 1. Фейковый ACE-Step REST API (роль настоящего движка).
    $apiScript = Join-Path $root 'tools/mock-ace-step-api/mock_ace_step_api.py'
    $apiArgs = @($pyPrefix) + @($apiScript, '--port', $apiPort, '--api-key', $UpstreamKey, '--delay-ms', '300')
    $apiProc = Start-Process -FilePath $pyExe -PassThru -WindowStyle Hidden `
        -ArgumentList $apiArgs -RedirectStandardOutput $apiOut -RedirectStandardError $apiErr
    if (-not (Wait-Health $apiPort)) { throw "фейковый ACE-Step API не поднялся: см. $apiErr" }

    # 2. Мост: наш http_json ↔ REST апстрима.
    $bridgeScript = Join-Path $root 'tools/ace-step-bridge/bridge.py'
    $bridgeArgs = @($pyPrefix) + @(
        $bridgeScript, '--port', $bridgePort, '--host', '127.0.0.1',
        '--upstream', $apiBase, '--api-key', $UpstreamKey,
        '--token', $BridgeToken, '--poll-sec', '0.2'
    )
    $bridgeProc = Start-Process -FilePath $pyExe -PassThru -WindowStyle Hidden `
        -ArgumentList $bridgeArgs -RedirectStandardOutput $bridgeOut -RedirectStandardError $bridgeErr
    if (-not (Wait-Health $bridgePort)) { throw "мост не поднялся: см. $bridgeErr" }

    # 3. Каталог для воркера: ОДИН движок (мост) + выключенный призрак, который не
    # должен задирать оценку VRAM для гейта балансера.
    $catalog = [ordered]@{
        version = 1
        notices = @('временный каталог ace-step smoke')
        engines = @(
            [ordered]@{
                id = 'ace-step-1.5'; kind = 'audio'; protocol = 'http_json'
                endpoint = $bridgeBase; tokenEnv = 'ACESTEP_BRIDGE_TOKEN'
                cancelGenerating = $false; timeoutSec = 120
                models = @([ordered]@{ id = 'acestep-v15-turbo'; vramMb = 4000; formats = @('wav', 'flac', 'mp3'); default = $true; steps = 3 })
            },
            [ordered]@{
                id = 'ghost-ace'; kind = 'audio'; protocol = 'http_json'
                endpoint = 'http://127.0.0.1:1'; enabled = $false
                models = @([ordered]@{ id = 'ghost'; vramMb = 9000; formats = @('wav') })
            }
        )
    }
    $catalogJson = $catalog | ConvertTo-Json -Depth 8
    [System.IO.File]::WriteAllText($catalogPath, $catalogJson, (New-Object System.Text.UTF8Encoding($false)))

    $env:ACESTEP_BRIDGE_TOKEN = $BridgeToken
    $env:MEDIA_API_TOKEN = $BridgeToken
    $workerProc = Start-Process -FilePath $workerExe -PassThru -WindowStyle Hidden `
        -ArgumentList @('-port', $workerPort, '-artifacts-dir', $artDir, '-catalog', $catalogPath) `
        -RedirectStandardOutput $workerOut -RedirectStandardError $workerErr
    if (-not (Wait-Health $workerPort)) { throw "воркер не поднялся: см. $workerErr" }

    # A1–A2: живые звенья цепочки.
    $r = Invoke-Http -Url "$apiBase/health"
    Check 'A1 фейковый ACE-Step API health' ($r.Status -eq 200) "(HTTP $($r.Status))"
    $r = Invoke-Http -Url "$bridgeBase/health"
    Check 'A2 мост health (апстрим доступен)' ($r.Status -eq 200) "(HTTP $($r.Status))"

    # A3: каталог дошёл, оценка VRAM — по включённым моделям.
    $r = Invoke-Http -Url "$base/api/media/capabilities" -Headers $headers
    $caps = $r.Body | ConvertFrom-Json
    $eng = @{}
    foreach ($e in $caps.engines) { $eng[$e.id] = $e }
    Check 'A3 capabilities: мост ready, VRAM по включённым' `
        ($r.Status -eq 200 -and $caps.source -like 'catalog:*' -and
         $eng['ace-step-1.5'].status -eq 'ready' -and $caps.limits.vramEstimateMb -eq 4000) `
        "status=$($eng['ace-step-1.5'].status) vram=$($caps.limits.vramEstimateMb)"

    # A4: health-проба движка идёт через мост в апстрим.
    $r = Invoke-Http -Url "$base/api/media/engines" -Headers $headers
    $engines = $r.Body | ConvertFrom-Json
    $ace = $engines.engines | Where-Object { $_.id -eq 'ace-step-1.5' }
    Check 'A4 /engines: проба моста → апстрим' `
        ($r.Status -eq 200 -and $ace.status -eq 'ready') "status=$($ace.status)"

    # A5–A6: задание WAV + ПРОВЕРКА ПЕРЕВОДА полей в апстриме.
    $r = Invoke-Http -Method POST -Url "$base/api/media/jobs" -Headers $headers `
        -Body '{"model":"ace-step-1.5/acestep-v15-turbo","format":"wav","steps":3,"seed":42,"prompt":"lo-fi beat","lyrics":"la la","durationSec":30}'
    $wavJob = $r.Body | ConvertFrom-Json
    $j = Wait-State "$base/api/media/jobs/$($wavJob.id)" $headers 'completed'
    $wavPath = Join-Path $WorkDir 'ace.wav'
    Save-File "$base/api/media/artifacts/$($wavJob.id)/output.wav" $headers $wavPath
    Check 'A5 задание через мост → WAV (RIFF)' `
        ($j.state -eq 'completed' -and (Magic-Of $wavPath) -eq 'RIFF') `
        "state=$($j.state) magic=$(Magic-Of $wavPath) error=$($j.error)"

    $up = (Invoke-Http -Url "$apiBase/last_request" -Headers @{ 'Authorization' = "Bearer $UpstreamKey" }).Body | ConvertFrom-Json
    $uq = $up.data
    Check 'A6 перевод полей в ACE-Step (format/steps/seed/duration)' `
        ($uq.audio_format -eq 'wav' -and $uq.inference_steps -eq 3 -and $uq.seed -eq 42 -and
         $uq.use_random_seed -eq $false -and $uq.audio_duration -eq 30 -and
         $uq.model -eq 'acestep-v15-turbo' -and $uq.prompt -eq 'lo-fi beat' -and $uq.lyrics -eq 'la la') `
        "format=$($uq.audio_format) steps=$($uq.inference_steps) seed=$($uq.seed) dur=$($uq.audio_duration) model=$($uq.model)"

    # A7: второй формат — файл пришёл ССЫЛКОЙ и был скачан мостом.
    $r = Invoke-Http -Method POST -Url "$base/api/media/jobs" -Headers $headers -Body '{"format":"flac","steps":2}'
    $flacJob = $r.Body | ConvertFrom-Json
    $fj = Wait-State "$base/api/media/jobs/$($flacJob.id)" $headers 'completed'
    $flacPath = Join-Path $WorkDir 'ace.flac'
    Save-File "$base/api/media/artifacts/$($flacJob.id)/output.flac" $headers $flacPath
    Check 'A7 FLAC: скачивание по ссылке /v1/audio' `
        ($fj.state -eq 'completed' -and (Magic-Of $flacPath) -eq 'fLaC') `
        "state=$($fj.state) magic=$(Magic-Of $flacPath)"

    # A8: опечатка в модели — 400, а не «сгенерировали чем-то другим».
    $r = Invoke-Http -Method POST -Url "$base/api/media/jobs" -Headers $headers -Body '{"model":"ace-step-9","format":"wav"}'
    Check 'A8 неизвестная модель 400' ($r.Status -eq 400) "(HTTP $($r.Status))"

    # A9: отказ апстрима (status=2) доходит до карточки задания кодом моста.
    Invoke-Http -Method POST -Url "$apiBase/mode" -Headers @{ 'Authorization' = "Bearer $UpstreamKey" } `
        -Body '{"failNext":true}' | Out-Null
    $r = Invoke-Http -Method POST -Url "$base/api/media/jobs" -Headers $headers -Body '{"format":"wav","steps":2}'
    $failJob = $r.Body | ConvertFrom-Json
    $failj = Wait-State "$base/api/media/jobs/$($failJob.id)" $headers 'failed'
    Check 'A9 отказ ACE-Step → failed с кодом acestep_failed' `
        ($failj.state -eq 'failed' -and $failj.error -like '*acestep_failed*') `
        "state=$($failj.state) error=$($failj.error)"


    # A9b: ТРАНЗИЕНТНЫЙ обрыв опроса. Живой случай (2026-11-28, настоящий ACE-Step):
    # пока апстрим считает клип, он не принимает новое соединение, и мост убивал
    # УСПЕШНУЮ задачу на 90-й секунде. Инъекция: два ближайших опроса обрываются
    # БЕЗ ответа — мост обязан повторить и довести задание до completed.
    Invoke-Http -Method POST -Url "$apiBase/mode" -Headers @{ 'Authorization' = "Bearer $UpstreamKey" } `
        -Body '{"dropPollsNext":2}' | Out-Null
    $r = Invoke-Http -Method POST -Url "$base/api/media/jobs" -Headers $headers -Body '{"format":"wav","steps":2}'
    $retryJob = $r.Body | ConvertFrom-Json
    $rj = Wait-State "$base/api/media/jobs/$($retryJob.id)" $headers 'completed' 30
    Check 'A9b обрыв опроса апстрима → мост повторяет, задание completed' `
        ($rj.state -eq 'completed') "state=$($rj.state) error=$($rj.error)"
    # A10–A11: жизненный цикл: load проксируется в /v1/init, unload честно 501.
    $r = Invoke-Http -Method POST -Url "$base/api/media/engines/ace-step-1.5/load" -Headers $headers -Body '{"model":"acestep-v15-turbo"}'
    Check 'A10 load → /v1/init (200)' ($r.Status -eq 200) "(HTTP $($r.Status))"
    $r = Invoke-Http -Method POST -Url "$base/api/media/engines/ace-step-1.5/unload" -Headers $headers -Body '{}'
    Check 'A11 unload → 501 lifecycle_unsupported' `
        ($r.Status -eq 501 -and $r.Body -like '*lifecycle_unsupported*') "(HTTP $($r.Status))"

    # A12: отмена в полёте. Мост НЕ умеет отменять задачу в ACE-Step
    # (cancelGenerating=false): воркер рвёт соединение и помечает задание
    # canceled, а сама задача на движке довершится — это обещано в §4.3.
    Invoke-Http -Method POST -Url "$apiBase/mode" -Headers @{ 'Authorization' = "Bearer $UpstreamKey" } `
        -Body '{"delayMs":2000}' | Out-Null
    $r = Invoke-Http -Method POST -Url "$base/api/media/jobs" -Headers $headers -Body '{"format":"wav","steps":2}'
    $longJob = $r.Body | ConvertFrom-Json
    Start-Sleep -Milliseconds 500
    $r = Invoke-Http -Method DELETE -Url "$base/api/media/jobs/$($longJob.id)" -Headers $headers
    $cj = Wait-State "$base/api/media/jobs/$($longJob.id)" $headers 'canceled' 20
    Invoke-Http -Method POST -Url "$apiBase/mode" -Headers @{ 'Authorization' = "Bearer $UpstreamKey" } `
        -Body '{"delayMs":300}' | Out-Null
    Check 'A12 отмена в полёте → canceled (задача на движке довершится)' `
        ($r.Status -eq 200 -and $cj.state -eq 'canceled') "delete=$($r.Status) state=$($cj.state)"

    $script:ok = $true
}
finally {
    foreach ($p in @($workerProc, $bridgeProc, $apiProc)) {
        if ($p -and -not $p.HasExited) { Stop-Process -Id $p.Id -Force -ErrorAction SilentlyContinue }
    }
    Remove-Item Env:\ACESTEP_BRIDGE_TOKEN -ErrorAction SilentlyContinue
    Remove-Item Env:\MEDIA_API_TOKEN -ErrorAction SilentlyContinue
    if ($script:ok -and $script:failed -eq 0) {
        Remove-Item -LiteralPath $WorkDir -Recurse -Force -ErrorAction SilentlyContinue
    } else {
        Write-Host "=== каталог с логами сохранён: $WorkDir ===" -ForegroundColor Yellow
    }
    Write-Host ''
    Write-Host ("ИТОГО: PASS={0} FAIL={1}" -f $script:passed, $script:failed) -ForegroundColor $(if ($script:ok -and $script:failed -eq 0) { 'Green' } else { 'Red' })
}

if ($script:failed -gt 0) { exit 1 }
