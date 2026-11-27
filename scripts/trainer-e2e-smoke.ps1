#Requires -Version 5.1
# =============================================================================
# trainer-e2e-smoke.ps1 — живой прогон костяка тренера БЕЗ Docker и БЕЗ GPU.
# =============================================================================
# ЧТО ДЕЛАЕТ. Собирает cmd/trainer, поднимает отдельным процессом на свободном
# порту и проверяет контракт: health, capabilities, авторизация, постановка
# прогона, прогресс, артефакт run.json, лимит активных прогонов, отмена.
#
# ПОЧЕМУ БЕЗ GPU. Настоящий прогон (Unsloth) — фаза A1; здесь проверяется то,
# что не зависит от карты: очередь, коды ответов, отмена и артефакты. Скрипт
# можно гонять одновременно со стендом: свой порт (18097), свой каталог, всё
# гасится в finally.
#
# ЗАПУСК:
#   powershell -ExecutionPolicy Bypass -File scripts\trainer-e2e-smoke.ps1
# =============================================================================
[CmdletBinding()]
param(
    [int]$Port = 18097,
    [switch]$SkipBuild,
    [string]$Token = 'smoke-token',
    [string]$WorkDir = ''
)

$ErrorActionPreference = 'Stop'
$script:failed = 0
$script:passed = 0
$root = Split-Path -Parent $PSScriptRoot

if ([string]::IsNullOrWhiteSpace($WorkDir)) {
    $WorkDir = Join-Path $env:TEMP ("ol-trainer-smoke-" + $PID)
}
$runsDir = Join-Path $WorkDir 'runs'
$exe = Join-Path $WorkDir 'trainer.exe'
$outLog = Join-Path $WorkDir 'trainer.out.log'
$errLog = Join-Path $WorkDir 'trainer.err.log'
New-Item -ItemType Directory -Force -Path $WorkDir, $runsDir | Out-Null

function Check([string]$Name, [bool]$Ok, [string]$Detail = '') {
    if ($Ok) {
        $script:passed++
        Write-Host ("  PASS  {0} {1}" -f $Name, $Detail) -ForegroundColor Green
    } else {
        $script:failed++
        Write-Host ("  FAIL  {0} {1}" -f $Name, $Detail) -ForegroundColor Red
    }
}

# Invoke-Http — HttpWebRequest: в PS 5.1 нет -SkipHttpErrorCheck, а нужны КОДЫ
# (401/429 — это проверяемый контракт, а не сбой).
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

$headers = @{ 'X-API-Token' = $Token }
$proc = $null

try {
    $Port = Get-FreePort $Port
    $base = "http://127.0.0.1:$Port"
    Write-Host "=== trainer-e2e-smoke: порт $Port, каталог $WorkDir ===" -ForegroundColor Cyan

    if (-not $SkipBuild) {
        Write-Host '--- build ---'
        Push-Location $root
        try {
            & go build -o $exe ./cmd/trainer 2>&1 | Write-Host
            if ($LASTEXITCODE -ne 0) { throw "сборка trainer упала (exit $LASTEXITCODE)" }
        } finally { Pop-Location }
    }
    if (-not (Test-Path -LiteralPath $exe)) { throw "нет бинаря: $exe (запустите без -SkipBuild)" }

    $env:TRAINER_API_TOKEN = $Token
    # max-active=1: обучение эксклюзивно, лимит проверяется отдельным шагом.
    $proc = Start-Process -FilePath $exe -PassThru -WindowStyle Hidden `
        -ArgumentList @('-port', $Port, '-runs-dir', $runsDir, '-mock-steps', '3', '-mock-delay-ms', '20', '-max-active', '1') `
        -RedirectStandardOutput $outLog -RedirectStandardError $errLog
    if (-not (Wait-Health $Port)) { throw "тренер не поднялся: см. $errLog" }

    $r = Invoke-Http -Url "$base/health"
    Check 'T1 health 200' ($r.Status -eq 200) "(HTTP $($r.Status))"

    $r = Invoke-Http -Url "$base/api/train/capabilities" -Headers $headers
    $caps = $r.Body | ConvertFrom-Json
    Check 'T2 capabilities' ($r.Status -eq 200 -and $caps.surface -eq '/api/train') "gpu=$($caps.gpu)"

    $r = Invoke-Http -Url "$base/api/train/capabilities"
    Check 'T3 без токена 401' ($r.Status -eq 401) "(HTTP $($r.Status))"

    $r = Invoke-Http -Method POST -Url "$base/api/train/jobs" -Headers $headers -Body '{"model":"qwen3.5-9b","base":"Qwen/Qwen3.5-9B","dataset":"demo","steps":3}'
    $job = $r.Body | ConvertFrom-Json
    Check 'T4 POST job 202' ($r.Status -eq 202 -and $job.id) "id=$($job.id)"

    $deadline = (Get-Date).AddSeconds(20)
    do {
        Start-Sleep -Milliseconds 100
        $j = ((Invoke-Http -Url "$base/api/train/jobs/$($job.id)" -Headers $headers).Body | ConvertFrom-Json)
    } while (($j.state -notin @('completed', 'failed', 'canceled')) -and ((Get-Date) -lt $deadline))
    Check 'T5 прогон completed' ($j.state -eq 'completed') "state=$($j.state) progress=$($j.progress)"

    $runPath = Join-Path $WorkDir 'run.json'
    $wc = New-Object System.Net.WebClient
    $wc.Headers.Add('X-API-Token', $Token)
    $wc.DownloadFile("$base/api/train/artifacts/$($job.id)/run.json", $runPath)
    $wc.Dispose()
    $run = Get-Content -Raw -LiteralPath $runPath | ConvertFrom-Json
    Check 'T6 артефакт run.json' ($run.mock -eq $true -and $run.base -eq 'Qwen/Qwen3.5-9B') "base=$($run.base)"

    # Лимит: пока идёт длинный прогон, второй получает 429.
    $r = Invoke-Http -Method POST -Url "$base/api/train/jobs" -Headers $headers -Body '{"steps":200}'
    $longJob = $r.Body | ConvertFrom-Json
    $r2 = Invoke-Http -Method POST -Url "$base/api/train/jobs" -Headers $headers -Body '{"steps":3}'
    Check 'T7 лимит активных 429' ($r2.Status -eq 429) "(HTTP $($r2.Status))"

    $r = Invoke-Http -Method DELETE -Url "$base/api/train/jobs/$($longJob.id)" -Headers $headers
    Check 'T8 DELETE running 200' ($r.Status -eq 200) "(HTTP $($r.Status))"
    $deadline = (Get-Date).AddSeconds(10)
    do {
        Start-Sleep -Milliseconds 100
        $lj = ((Invoke-Http -Url "$base/api/train/jobs/$($longJob.id)" -Headers $headers).Body | ConvertFrom-Json)
    } while (($lj.state -ne 'canceled') -and ((Get-Date) -lt $deadline))
    Check 'T9 прогон canceled' ($lj.state -eq 'canceled') "state=$($lj.state)"
} finally {
    if ($proc -and -not $proc.HasExited) {
        Stop-Process -Id $proc.Id -Force -ErrorAction SilentlyContinue
    }
    Remove-Item Env:TRAINER_API_TOKEN -ErrorAction SilentlyContinue
}

Write-Host ''
Write-Host ("ИТОГО: PASS={0} FAIL={1}" -f $script:passed, $script:failed) -ForegroundColor Cyan
if ($script:failed -gt 0) {
    Write-Host "лог тренера: $errLog" -ForegroundColor Yellow
    exit 1
}
exit 0
