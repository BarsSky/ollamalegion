#Requires -Version 5.1
# =============================================================================
# media-engines-mock-e2e-smoke.ps1 — контракт движка на PYTHON-моке без GPU.
# =============================================================================
# ЧЕМ ОТЛИЧАЕТСЯ ОТ media-engines-e2e-smoke.ps1. Тот проверяет Go-эталон
# (cmd/mediaengine-fake): поток NDJSON, работающий /cancel, поддержку /load.
# Этот — вторую реализацию протокола (docs/features/media-engines.ru.md §4),
# написанную на Python на стандартной библиотеке:
#
#   tools/mock-media-engine/mock_media_engine.py
#
# и проверяет РОВНО ТЕ ветки контракта, которых Go-эталон не касается:
#   * ответ ОДНИМ JSON-объектом, а не потоком (§4.2: «движку на FastAPI/Gradio
#     не нужно уметь поток»);
#   * `done` с пустым списком артефактов → задание обязано стать failed, а не
#     отдать клиенту пустоту;
#   * 404 на /cancel (§4.3: отмена — закрытое соединение, /cancel — вежливость);
#   * 501 на /load (§4.4: «жизненным циклом не управляю») → своя ручка обязана
#     ответить 501 lifecycle_unsupported, а не «загружено»;
#   * отмена В ПОЛЁТЕ при потоковом ответе Python-движка.
#
# ЗАЧЕМ ИМЕННО PYTHON. Настоящий ACE-Step — python-сервис: этот мок — рабочий
# образец для его адаптера (образец «как должен выглядеть движок», а не
# «как устроен воркер»). Проверка контракта двумя реализациями ловит расхождение
# «воркер случайно понимает только свой Go-эталон».
#
# ЗАПУСК (ни Docker, ни GPU, ни весов):
#   powershell -ExecutionPolicy Bypass -File scripts\media-engines-mock-e2e-smoke.ps1
#   powershell -ExecutionPolicy Bypass -File scripts\media-engines-mock-e2e-smoke.ps1 -SkipBuild
#
# СВОИ ПОРТЫ И СВОЙ КАТАЛОГ: стенд (18080-18097) не трогаем, порты от 18160,
# каталог и артефакты — во временном каталоге, оба процесса гасятся в finally.
# =============================================================================
[CmdletBinding()]
param(
    [string]$Token = 'mock-engine-e2e-token',
    [string]$WorkDir = '',
    # Пусто = найти python в PATH (или py -3). Явный путь — для машины, где
    # интерпретатор живёт вне PATH.
    [string]$Python = '',
    [switch]$SkipBuild
)

$ErrorActionPreference = 'Stop'
$script:failed = 0
$script:passed = 0
$root = Split-Path -Parent $PSScriptRoot

if ([string]::IsNullOrWhiteSpace($WorkDir)) {
    $WorkDir = Join-Path $env:TEMP ("ol-media-mock-engine-" + $PID)
}
$artDir = Join-Path $WorkDir 'artifacts'
$catalogPath = Join-Path $WorkDir 'catalog.json'
$workerExe = Join-Path $WorkDir 'mediaworker.exe'
$workerOut = Join-Path $WorkDir 'worker.out.log'
$workerErr = Join-Path $WorkDir 'worker.err.log'
$engineOut = Join-Path $WorkDir 'engine.out.log'
$engineErr = Join-Path $WorkDir 'engine.err.log'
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
# -SkipHttpErrorCheck, и 401/400/501 приходят исключением, а нам нужны КОДЫ.
function Invoke-Http {
    param(
        [string]$Method = 'GET',
        [string]$Url,
        [hashtable]$Headers = @{},
        [string]$Body = '',
        [int]$TimeoutMs = 30000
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

# Wait-State — ждать конечного состояния задания (completed/failed/canceled).
function Wait-State([string]$Url, [hashtable]$Headers, [string]$State, [int]$TimeoutSec = 30) {
    $deadline = (Get-Date).AddSeconds($TimeoutSec)
    $job = $null
    while ((Get-Date) -lt $deadline) {
        Start-Sleep -Milliseconds 100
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
    if ($cmd) {
        $pyExe = $cmd.Source
    } else {
        $py = Get-Command py -ErrorAction SilentlyContinue
        if ($py) {
            $pyExe = $py.Source
            $pyPrefix = @('-3')
        }
    }
}
if (-not $pyExe) {
    throw "не найден python: контракт движка проверяется на python-моке (tools/mock-media-engine). Установите Python 3.8+ или укажите -Python <путь>"
}

$headers = @{ 'X-API-Token' = $Token }
$workerProc = $null
$engineProc = $null
$script:ok = $false

try {
    $enginePort = Get-FreePort 18160
    $workerPort = Get-FreePort ($enginePort + 1)
    $engineBase = "http://127.0.0.1:$enginePort"
    $base = "http://127.0.0.1:$workerPort"
    Write-Host "=== media-engines-mock-e2e: worker=$workerPort engine=$enginePort python=$pyExe ===" -ForegroundColor Cyan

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

    # Каталог: тот же python-мок обслуживает оба вида (audio/mesh) и один
    # выключенный движок — по нему проверяется, что оценка VRAM для гейта
    # балансера берётся по ВКЛЮЧЁННЫМ моделям.
    $catalog = [ordered]@{
        version = 1
        notices = @('временный каталог smoke-проверки python-мока движка')
        engines = @(
            [ordered]@{
                id = 'mock-ace-audio'; kind = 'audio'; protocol = 'http_json'
                endpoint = $engineBase; tokenEnv = 'MOCK_ENGINE_TOKEN'
                cancelGenerating = $false; timeoutSec = 120
                models = @([ordered]@{ id = 'mock-ace-turbo'; vramMb = 4096; formats = @('wav'); default = $true; steps = 3 })
            },
            [ordered]@{
                id = 'mock-ace-mesh'; kind = 'mesh'; protocol = 'http_json'
                endpoint = $engineBase; tokenEnv = 'MOCK_ENGINE_TOKEN'
                cancelGenerating = $false; timeoutSec = 120
                models = @([ordered]@{ id = 'mock-ace-mesh'; vramMb = 2048; formats = @('glb'); default = $true; steps = 2 })
            },
            [ordered]@{
                id = 'ghost-ace'; kind = 'audio'; protocol = 'http_json'
                endpoint = 'http://127.0.0.1:1'; enabled = $false
                models = @([ordered]@{ id = 'ghost'; vramMb = 8000; formats = @('wav') })
            }
        )
    }
    # Без BOM: json-декодер воркера BOM терпит, но писать файл, который не
    # читается стандартным парсером, незачем (§8, ловушка 2).
    $catalogJson = $catalog | ConvertTo-Json -Depth 8
    [System.IO.File]::WriteAllText($catalogPath, $catalogJson, (New-Object System.Text.UTF8Encoding($false)))

    $env:MOCK_ENGINE_TOKEN = $Token
    $mockScript = Join-Path $root 'tools/mock-media-engine/mock_media_engine.py'
    if (-not (Test-Path -LiteralPath $mockScript)) { throw "нет мока движка: $mockScript" }
    # --single-object: главная проверка этого сценария (не-потоковый ответ).
    # --no-lifecycle: 501 на /load (движок грузит модель сам).
    # --no-cancel: 404 на /cancel (отмена — закрытое соединение).
    $engineArgs = @($pyPrefix) + @(
        $mockScript, '--port', $enginePort, '--token', $Token,
        '--single-object', '--no-lifecycle', '--no-cancel', '--delay-ms', '10', '--steps', '3'
    )
    $engineProc = Start-Process -FilePath $pyExe -PassThru -WindowStyle Hidden `
        -ArgumentList $engineArgs `
        -RedirectStandardOutput $engineOut -RedirectStandardError $engineErr
    if (-not (Wait-Health $enginePort)) { throw "python-мок движка не поднялся: см. $engineErr" }

    $env:MEDIA_API_TOKEN = $Token
    $workerProc = Start-Process -FilePath $workerExe -PassThru -WindowStyle Hidden `
        -ArgumentList @('-port', $workerPort, '-artifacts-dir', $artDir, '-catalog', $catalogPath) `
        -RedirectStandardOutput $workerOut -RedirectStandardError $workerErr
    if (-not (Wait-Health $workerPort)) { throw "воркер не поднялся с каталогом: см. $workerErr" }

    # M1–M3: каталог дошёл до воркера, движки готовы, выключенный не участвует.
    $r = Invoke-Http -Url "$base/health"
    Check 'M1 health 200' ($r.Status -eq 200) "(HTTP $($r.Status))"

    $r = Invoke-Http -Url "$base/api/media/capabilities" -Headers $headers
    $caps = $r.Body | ConvertFrom-Json
    $byId = @{}
    foreach ($e in $caps.engines) { $byId[$e.id] = $e }
    Check 'M2 capabilities из каталога' `
        ($r.Status -eq 200 -and $caps.source -like 'catalog:*' -and
         $byId.ContainsKey('mock-ace-audio') -and $byId['mock-ace-audio'].status -eq 'ready') `
        "source=$($caps.source) mock=$($byId['mock-ace-audio'].status)"

    $r = Invoke-Http -Url "$base/api/media/engines" -Headers $headers
    $engines = $r.Body | ConvertFrom-Json
    $mock = $engines.engines | Where-Object { $_.id -eq 'mock-ace-audio' }
    Check 'M3 /engines: живая health-проба python-мока' `
        ($r.Status -eq 200 -and $mock.status -eq 'ready') "status=$($mock.status) total=$($engines.total)"

    # M4: не-потоковый ответ (один JSON-объект) → completed + настоящий WAV.
    $r = Invoke-Http -Method POST -Url "$base/api/media/jobs" -Headers $headers `
        -Body '{"model":"mock-ace-audio/mock-ace-turbo","format":"wav","steps":2,"prompt":"lo-fi"}'
    $wavJob = $r.Body | ConvertFrom-Json
    $j = Wait-State "$base/api/media/jobs/$($wavJob.id)" $headers 'completed'
    $wavPath = Join-Path $WorkDir 'single-object.wav'
    Save-File "$base/api/media/artifacts/$($wavJob.id)/output.wav" $headers $wavPath
    $wavMagic = Magic-Of $wavPath
    Check 'M4 один JSON-объект → WAV (RIFF)' `
        ($j.state -eq 'completed' -and $wavMagic -eq 'RIFF') "state=$($j.state) magic=$wavMagic error=$($j.error)"

    # M5: mesh тем же моком — форматы вида audio/mesh не путаются.
    $r = Invoke-Http -Method POST -Url "$base/api/media/jobs" -Headers $headers -Body '{"format":"glb","steps":2}'
    $glbJob = $r.Body | ConvertFrom-Json
    $gj = Wait-State "$base/api/media/jobs/$($glbJob.id)" $headers 'completed'
    $glbPath = Join-Path $WorkDir 'single-object.glb'
    Save-File "$base/api/media/artifacts/$($glbJob.id)/output.glb" $headers $glbPath
    Check 'M5 mesh (GLB) через тот же мок' `
        ($gj.state -eq 'completed' -and (Magic-Of $glbPath) -eq 'glTF') "state=$($gj.state) magic=$(Magic-Of $glbPath)"

    # M6: отказ движка ОДНИМ объектом доходит до карточки задания с кодом.
    Invoke-Http -Method POST -Url "$engineBase/mode" -Headers $headers `
        -Body '{"failNext":true,"failCode":"cuda_oom","failMessage":"CUDA out of memory"}' | Out-Null
    $r = Invoke-Http -Method POST -Url "$base/api/media/jobs" -Headers $headers -Body '{"format":"wav","steps":1}'
    $failJob = $r.Body | ConvertFrom-Json
    $fj = Wait-State "$base/api/media/jobs/$($failJob.id)" $headers 'failed'
    Check 'M6 отказ движка (один объект) → failed с кодом' `
        ($fj.state -eq 'failed' -and $fj.error -like '*cuda_oom*') "state=$($fj.state) error=$($fj.error)"

    # M7: `done` без артефактов — воркер обязан провалить задание, а не отдать
    # клиенту ссылку на несуществующий файл.
    Invoke-Http -Method POST -Url "$engineBase/mode" -Headers $headers -Body '{"omitArtifacts":true}' | Out-Null
    $r = Invoke-Http -Method POST -Url "$base/api/media/jobs" -Headers $headers -Body '{"format":"wav","steps":1}'
    $emptyJob = $r.Body | ConvertFrom-Json
    $ej = Wait-State "$base/api/media/jobs/$($emptyJob.id)" $headers 'failed'
    Invoke-Http -Method POST -Url "$engineBase/mode" -Headers $headers -Body '{"omitArtifacts":false}' | Out-Null
    Check 'M7 done без артефактов → failed' `
        ($ej.state -eq 'failed' -and $ej.error -like '*артефакт*') "state=$($ej.state) error=$($ej.error)"

    # M8: движок без жизненного цикла → 501 lifecycle_unsupported (не «загружено»).
    $r = Invoke-Http -Method POST -Url "$base/api/media/engines/mock-ace-audio/load" -Headers $headers -Body '{}'
    Check 'M8 load без lifecycle → 501 lifecycle_unsupported' `
        ($r.Status -eq 501 -and $r.Body -like '*lifecycle_unsupported*') "(HTTP $($r.Status)) $($r.Body)"

    # M9: отмена В ПОЛЁТЕ на потоковом ответе python-движка. /cancel у мока
    # отключён (404): отмена должна работать закрытым соединением.
    Invoke-Http -Method POST -Url "$engineBase/mode" -Headers $headers `
        -Body '{"stream":true,"delayMs":150,"steps":100}' | Out-Null
    $r = Invoke-Http -Method POST -Url "$base/api/media/jobs" -Headers $headers -Body '{"format":"wav"}'
    $longJob = $r.Body | ConvertFrom-Json
    Start-Sleep -Milliseconds 400
    $r = Invoke-Http -Method DELETE -Url "$base/api/media/jobs/$($longJob.id)" -Headers $headers
    $cj = Wait-State "$base/api/media/jobs/$($longJob.id)" $headers 'canceled' 15
    Invoke-Http -Method POST -Url "$engineBase/mode" -Headers $headers `
        -Body '{"stream":false,"delayMs":10,"steps":3}' | Out-Null
    Check 'M9 отмена в полёте (поток) → canceled' `
        ($r.Status -eq 200 -and $cj.state -eq 'canceled') "delete=$($r.Status) state=$($cj.state)"

    # M10: оценка VRAM для гейта — максимум по ВКЛЮЧЁННЫМ моделям (ghost 8000
    # выключен, значит 4096).
    Check 'M10 vramEstimateMb по включённым' ($caps.limits.vramEstimateMb -eq 4096) "vramEstimateMb=$($caps.limits.vramEstimateMb)"

    # M11: опечатка в модели — 400 с перечнем, а не «сгенерировали чем-то другим».
    $r = Invoke-Http -Method POST -Url "$base/api/media/jobs" -Headers $headers -Body '{"model":"ace-step-9","format":"wav"}'
    Check 'M11 неизвестная модель 400' ($r.Status -eq 400 -and $r.Body -like '*неизвестна*') "(HTTP $($r.Status))"

    $script:ok = $true
}
finally {
    foreach ($p in @($workerProc, $engineProc)) {
        if ($p -and -not $p.HasExited) { Stop-Process -Id $p.Id -Force -ErrorAction SilentlyContinue }
    }
    Remove-Item Env:\MOCK_ENGINE_TOKEN -ErrorAction SilentlyContinue
    # Каталог удаляется только при полном успехе: при падении логи — единственное,
    # что объясняет причину (тот же принцип, что у Go-сценария).
    if ($script:ok -and $script:failed -eq 0) {
        Remove-Item -LiteralPath $WorkDir -Recurse -Force -ErrorAction SilentlyContinue
    } else {
        Write-Host "=== каталог с логами сохранён: $WorkDir ===" -ForegroundColor Yellow
    }
    Write-Host ''
    Write-Host ("ИТОГО: PASS={0} FAIL={1}" -f $script:passed, $script:failed) -ForegroundColor $(if ($script:ok -and $script:failed -eq 0) { 'Green' } else { 'Red' })
}

if ($script:failed -gt 0) { exit 1 }
