#Requires -Version 5.1
# =============================================================================
# media-engines-e2e-smoke.ps1 — сквозная проверка СЛОЯ ДВИЖКОВ без Docker и без GPU.
# =============================================================================
# ЧТО ДЕЛАЕТ. Поднимает два процесса: фейковый движок (cmd/mediaengine-fake) на
# своём порту и mediaworker на своём, со ВРЕМЕННЫМ каталогом движков, и проверяет
# весь путь задания через HTTP: выбор движка по формату и модели, прогресс,
# артефакт WAV/GLB, инъекцию отказа движка, отмену в полёте, служебную
# поверхность /api/media/engines и то, что выключенный движок не участвует.
#
# ЗАЧЕМ ОТДЕЛЬНЫЙ СКРИПТ. media-e2e-smoke.ps1 проверяет встроенную синтетику
# (внутри процесса воркера). Этот — то, что ломается иначе: обмен с ВНЕШНИМ
# движком по протоколу (docs/features/media-engines.ru.md §4). Без него ошибки
# адаптера всплывали бы только на живом ACE-Step, то есть тогда, когда тест уже
# дорог.
#
# СВОИ ПОРТЫ И СВОЙ КАТАЛОГ. Стенд (18080–18097) и его тесты не трогаем:
# порты берутся свободные от 18130, каталог и артефакты — во временном каталоге,
# оба процесса гасятся в finally.
#
# ЗАПУСК (Windows PowerShell 5.1 или 7):
#   powershell -ExecutionPolicy Bypass -File scripts\media-engines-e2e-smoke.ps1
#   powershell -ExecutionPolicy Bypass -File scripts\media-engines-e2e-smoke.ps1 -SkipBuild
# =============================================================================
[CmdletBinding()]
param(
    [string]$Token = 'engines-e2e-token',
    [string]$WorkDir = '',
    [switch]$SkipBuild
)

$ErrorActionPreference = 'Stop'
$script:failed = 0
$script:passed = 0
$root = Split-Path -Parent $PSScriptRoot

if ([string]::IsNullOrWhiteSpace($WorkDir)) {
    $WorkDir = Join-Path $env:TEMP ("ol-media-engines-" + $PID)
}
$artDir = Join-Path $WorkDir 'artifacts'
$catalogPath = Join-Path $WorkDir 'catalog.json'
$workerExe = Join-Path $WorkDir 'mediaworker.exe'
$engineExe = Join-Path $WorkDir 'mediaengine-fake.exe'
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
# -SkipHttpErrorCheck, и 401/400 приходят исключением, а нам нужны КОДЫ.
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

$headers = @{ 'X-API-Token' = $Token }
$workerProc = $null
$engineProc = $null
$script:ok = $false

try {
    $enginePort = Get-FreePort 18130
    $workerPort = Get-FreePort ($enginePort + 1)
    $engineBase = "http://127.0.0.1:$enginePort"
    $base = "http://127.0.0.1:$workerPort"
    Write-Host "=== media-engines-e2e: worker=$workerPort engine=$enginePort каталог=$WorkDir ===" -ForegroundColor Cyan

    if (-not $SkipBuild) {
        Write-Host '--- build ---'
        Push-Location $root
        try {
            & go build -o $workerExe ./cmd/mediaworker 2>&1 | Write-Host
            if ($LASTEXITCODE -ne 0) { throw "сборка mediaworker упала (exit $LASTEXITCODE)" }
            & go build -o $engineExe ./cmd/mediaengine-fake 2>&1 | Write-Host
            if ($LASTEXITCODE -ne 0) { throw "сборка mediaengine-fake упала (exit $LASTEXITCODE)" }
        } finally { Pop-Location }
    }
    foreach ($e in @($workerExe, $engineExe)) {
        if (-not (Test-Path -LiteralPath $e)) { throw "нет бинаря: $e (запустите без -SkipBuild)" }
    }

    # Каталог: два рабочих движка (один процесс, два вида) и один выключенный —
    # по нему проверяется, что «объявлен, но выключен» не попадает в работу.
    $catalog = [ordered]@{
        version = 1
        notices = @('временный каталог smoke-проверки слоя движков')
        engines = @(
            [ordered]@{
                id = 'fake-audio'; kind = 'audio'; protocol = 'http_json'
                endpoint = $engineBase; tokenEnv = 'FAKE_ENGINE_TOKEN'
                cancelGenerating = $true; timeoutSec = 120
                models = @([ordered]@{ id = 'fake-tone'; vramMb = 1024; formats = @('wav'); default = $true; steps = 3 })
            },
            [ordered]@{
                id = 'fake-mesh'; kind = 'mesh'; protocol = 'http_json'
                endpoint = $engineBase; tokenEnv = 'FAKE_ENGINE_TOKEN'
                cancelGenerating = $true; timeoutSec = 120
                models = @([ordered]@{ id = 'fake-cube'; vramMb = 2048; formats = @('glb'); default = $true; steps = 3 })
            },
            [ordered]@{
                id = 'ghost-audio'; kind = 'audio'; protocol = 'http_json'
                endpoint = 'http://127.0.0.1:1'; enabled = $false
                models = @([ordered]@{ id = 'ghost'; vramMb = 8000; formats = @('wav') })
            }
        )
    }
    # Каталог пишем БЕЗ BOM: воркер BOM терпит (проверено тестом), но писать
    # файл, который не читается стандартным json-парсером, незачем.
    $catalogJson = $catalog | ConvertTo-Json -Depth 8
    [System.IO.File]::WriteAllText($catalogPath, $catalogJson, (New-Object System.Text.UTF8Encoding($false)))

    $env:FAKE_ENGINE_TOKEN = $Token
    $engineProc = Start-Process -FilePath $engineExe -PassThru -WindowStyle Hidden `
        -ArgumentList @('-port', $enginePort, '-token', $Token, '-delay-ms', '10', '-steps', '3') `
        -RedirectStandardOutput $engineOut -RedirectStandardError $engineErr
    if (-not (Wait-Health $enginePort)) { throw "фейковый движок не поднялся: см. $engineErr" }

    $env:MEDIA_API_TOKEN = $Token
    $workerProc = Start-Process -FilePath $workerExe -PassThru -WindowStyle Hidden `
        -ArgumentList @('-port', $workerPort, '-artifacts-dir', $artDir, '-catalog', $catalogPath) `
        -RedirectStandardOutput $workerOut -RedirectStandardError $workerErr
    if (-not (Wait-Health $workerPort)) { throw "воркер не поднялся с каталогом: см. $workerErr" }

    # E1–E3: каталог дошёл до воркера, выключенный движок виден как disabled.
    $r = Invoke-Http -Url "$base/health"
    Check 'E1 health 200' ($r.Status -eq 200) "(HTTP $($r.Status))"

    $r = Invoke-Http -Url "$base/api/media/capabilities" -Headers $headers
    $caps = $r.Body | ConvertFrom-Json
    Check 'E2 capabilities из каталога' ($r.Status -eq 200 -and $caps.source -like 'catalog:*') "source=$($caps.source)"

    $byId = @{}
    foreach ($e in $caps.engines) { $byId[$e.id] = $e }
    Check 'E3 выключенный движок = disabled' `
        ($byId.ContainsKey('ghost-audio') -and $byId['ghost-audio'].status -eq 'disabled' -and $byId['fake-audio'].status -eq 'ready') `
        "fake-audio=$($byId['fake-audio'].status) ghost=$($byId['ghost-audio'].status)"

    # E4–E5: служебная поверхность движков и её авторизация.
    $r = Invoke-Http -Url "$base/api/media/engines" -Headers $headers
    $engines = $r.Body | ConvertFrom-Json
    $fake = $engines.engines | Where-Object { $_.id -eq 'fake-audio' }
    Check 'E4 /engines: живая health-проба' ($r.Status -eq 200 -and $fake.status -eq 'ready') "status=$($fake.status) total=$($engines.total)"

    $r = Invoke-Http -Url "$base/api/media/engines"
    Check 'E5 /engines без токена 401' ($r.Status -eq 401) "(HTTP $($r.Status))"

    # E6–E7: задание через ВНЕШНИЙ движок — оба вида, с проверкой магии файла.
    $r = Invoke-Http -Method POST -Url "$base/api/media/jobs" -Headers $headers `
        -Body '{"model":"fake-audio/fake-tone","format":"wav","steps":3,"prompt":"lo-fi"}'
    $wavJob = $r.Body | ConvertFrom-Json
    $j = Wait-State "$base/api/media/jobs/$($wavJob.id)" $headers 'completed'
    Check 'E6 задание через движок (WAV) completed' ($j.state -eq 'completed') "state=$($j.state) error=$($j.error)"

    $wavPath = Join-Path $WorkDir 'engine.wav'
    Save-File "$base/api/media/artifacts/$($wavJob.id)/output.wav" $headers $wavPath
    $bytes = [IO.File]::ReadAllBytes($wavPath)
    $magic = if ($bytes.Length -ge 4) { [Text.Encoding]::ASCII.GetString($bytes, 0, 4) } else { '' }
    Check 'E7 артефакт от движка (RIFF)' ($magic -eq 'RIFF' -and $bytes.Length -gt 1000) "magic=$magic size=$($bytes.Length)"

    $r = Invoke-Http -Method POST -Url "$base/api/media/jobs" -Headers $headers -Body '{"format":"glb","steps":2}'
    $glbJob = $r.Body | ConvertFrom-Json
    $gj = Wait-State "$base/api/media/jobs/$($glbJob.id)" $headers 'completed'
    $glbPath = Join-Path $WorkDir 'engine.glb'
    Save-File "$base/api/media/artifacts/$($glbJob.id)/output.glb" $headers $glbPath
    $gb = [IO.File]::ReadAllBytes($glbPath)
    $gmagic = if ($gb.Length -ge 4) { [Text.Encoding]::ASCII.GetString($gb, 0, 4) } else { '' }
    Check 'E8 mesh по умолчанию (glTF)' ($gj.state -eq 'completed' -and $gmagic -eq 'glTF') "state=$($gj.state) magic=$gmagic"

    # E9: опечатка в модели — 400 с перечнем, а не «сгенерировали чем-то другим».
    $r = Invoke-Http -Method POST -Url "$base/api/media/jobs" -Headers $headers -Body '{"model":"ace-step-9","format":"wav"}'
    Check 'E9 неизвестная модель 400' ($r.Status -eq 400 -and $r.Body -like '*неизвестна*') "(HTTP $($r.Status))"

    # E10: отказ движка доходит до карточки задания текстом движка.
    Invoke-Http -Method POST -Url "$engineBase/mode" -Headers $headers `
        -Body '{"failNext":true,"failCode":"cuda_oom","failMessage":"CUDA out of memory"}' | Out-Null
    $r = Invoke-Http -Method POST -Url "$base/api/media/jobs" -Headers $headers -Body '{"format":"wav","steps":2}'
    $failJob = $r.Body | ConvertFrom-Json
    $fj = Wait-State "$base/api/media/jobs/$($failJob.id)" $headers 'failed'
    Check 'E10 отказ движка → failed с кодом' `
        ($fj.state -eq 'failed' -and $fj.error -like '*cuda_oom*') "state=$($fj.state) error=$($fj.error)"

    # E10b: счётчики прогонов по движку (runs/failed/lastErrorCode). До этой
    # правки «какой движок медленный и по какому коду падает» видно было только
    # в логах контейнера: счётчики пула у балансера не различают движки.
    # К этому месту у fake-audio два прогона: E6 (успех) и E10 (cuda_oom).
    $r = Invoke-Http -Url "$base/api/media/engines" -Headers $headers
    $engList = $r.Body | ConvertFrom-Json
    $stats = ($engList.engines | Where-Object { $_.id -eq 'fake-audio' }).stats
    Check 'E10b счётчики движка: runs/failed/lastErrorCode' `
        ($r.Status -eq 200 -and $stats.runs -ge 2 -and $stats.failed -ge 1 -and
         $stats.lastErrorCode -eq 'cuda_oom') `
        "runs=$($stats.runs) failed=$($stats.failed) avgMs=$($stats.avgMs) code=$($stats.lastErrorCode)"

    # E11: отмена в полёте — задание становится canceled, а не доживает до артефакта.
    Invoke-Http -Method POST -Url "$engineBase/mode" -Headers $headers `
        -Body '{"delayMs":150,"steps":100}' | Out-Null
    $r = Invoke-Http -Method POST -Url "$base/api/media/jobs" -Headers $headers -Body '{"format":"wav"}'
    $longJob = $r.Body | ConvertFrom-Json
    Start-Sleep -Milliseconds 400
    $r = Invoke-Http -Method DELETE -Url "$base/api/media/jobs/$($longJob.id)" -Headers $headers
    $cj = Wait-State "$base/api/media/jobs/$($longJob.id)" $headers 'canceled' 15
    Check 'E11 отмена в полёте → canceled' ($r.Status -eq 200 -and $cj.state -eq 'canceled') "delete=$($r.Status) state=$($cj.state)"
    Invoke-Http -Method POST -Url "$engineBase/mode" -Headers $headers -Body '{"delayMs":10,"steps":3}' | Out-Null

    # E12: жизненный цикл модели — движок, который умеет load, получает 200.
    $r = Invoke-Http -Method POST -Url "$base/api/media/engines/fake-audio/load" -Headers $headers -Body '{}'
    Check 'E12 load модели → 200' ($r.Status -eq 200) "(HTTP $($r.Status))"

    # E13: оценка VRAM для гейта балансера = максимум по ВКЛЮЧЁННЫМ моделям
    # (ghost с 8000 МБ не должен её задирать).
    Check 'E13 vramEstimateMb по включённым' ($caps.limits.vramEstimateMb -eq 2048) "vramEstimateMb=$($caps.limits.vramEstimateMb)"

    $script:ok = $true
}
finally {
    foreach ($p in @($workerProc, $engineProc)) {
        if ($p -and -not $p.HasExited) { Stop-Process -Id $p.Id -Force -ErrorAction SilentlyContinue }
    }
    Remove-Item Env:\FAKE_ENGINE_TOKEN -ErrorAction SilentlyContinue
    # Каталог удаляется только при полном успехе: при падении (в том числе при
    # исключении ДО первой проверки) логи — единственное, что объясняет причину.
    if ($script:ok -and $script:failed -eq 0) {
        Remove-Item -LiteralPath $WorkDir -Recurse -Force -ErrorAction SilentlyContinue
    } else {
        Write-Host "=== каталог с логами сохранён: $WorkDir ===" -ForegroundColor Yellow
    }
    Write-Host ''
    Write-Host ("ИТОГО: PASS={0} FAIL={1}" -f $script:passed, $script:failed) -ForegroundColor $(if ($script:ok -and $script:failed -eq 0) { 'Green' } else { 'Red' })
}

if ($script:failed -gt 0) { exit 1 }
