#Requires -Version 5.1
# verify_thermal_control.ps1 — безопасная проверка API/железа обдува.
#
# Ничего не выставляет: только читает /api/v1/thermal/hosts и (если есть Docker)
# смотрит, видит ли cppworker-контейнер /sys/class/hwmon и /dev/ipmi.
# Для физической проверки apply/restore нужен Linux-хост с реальными каналами;
# на Windows/WSL-стенде скрипт честно покажет отсутствие каналов.
param(
    [string]$BaseUrl = "http://127.0.0.1:18081",
    [string]$Container = "ol-stack-cppworker-gpu",
    [switch]$RequireChannels,
    [switch]$SkipContainer
)
$ErrorActionPreference = "Stop"

$token = $env:CPPWORKER_API_TOKEN
if ([string]::IsNullOrWhiteSpace($token)) {
    $envFile = Join-Path (Split-Path -Parent $PSScriptRoot) "deployments\.env"
    if (Test-Path $envFile) {
        $line = (Select-String -Path $envFile -Pattern '^CPPWORKER_API_TOKEN=' | Select-Object -First 1).Line
        if ($line) { $token = $line.Substring($line.IndexOf('=') + 1).Trim().Trim('"') }
    }
}
if ([string]::IsNullOrWhiteSpace($token)) { throw "CPPWORKER_API_TOKEN не найден (env или deployments/.env)" }

$headers = @{ "X-API-Token" = $token }
try {
    $data = Invoke-RestMethod -Uri ($BaseUrl.TrimEnd('/') + "/api/v1/thermal/hosts") -Headers $headers -TimeoutSec 30
} catch {
    Write-Host "API /api/v1/thermal/hosts недоступен: $($_.Exception.Message)"
    exit 2
}

$hosts = @($data.hosts)
Write-Host ("hosts={0} controlLocked={1}" -f $hosts.Count, $data.controlLocked)
$channelsTotal = 0
foreach ($h in $hosts) {
    $th = $h.thermal
    $channels = @()
    if ($th -and $th.channels) { $channels = @($th.channels) }
    $channelsTotal += $channels.Count
    $kind = if ($h.cppWorkerPort -gt 0) { "cppworker:$($h.cppWorkerHost):$($h.cppWorkerPort)" }
            elseif ($h.hasAgent) { "agent:$($h.host):$($h.agentPort)" }
            else { "none" }
    $err = if ($h.agentError) { $h.agentError } else { "" }
    $hint = if ($th -and $th.hint) { $th.hint } else { "" }
    Write-Host ("host={0} label={1} target={2} channels={3} error={4} hint={5}" -f `
        $h.host, $h.hostLabel, $kind, $channels.Count, $err, $hint)
}

if (-not $SkipContainer) {
    if (Get-Command docker -ErrorAction SilentlyContinue) {
        $inside = @()
        try {
            $hw = @(& docker exec $Container ls /sys/class/hwmon 2>$null | Where-Object { $_ -and $_.Trim() })
            $inside += "hwmon=" + ($(if ($hw.Count) { ($hw -join ",") } else { "<empty>" }))
        } catch { $inside += "hwmon=<error>" }
        try {
            $ip = @(& docker exec $Container ls /dev/ipmi0 2>$null | Where-Object { $_ -and $_.Trim() })
            $inside += "ipmi=" + ($(if ($ip.Count) { ($ip -join ",") } else { "<none>" }))
        } catch { $inside += "ipmi=<none>" }
        Write-Host ("container[{0}] {1}" -f $Container, ($inside -join " "))
    } else {
        Write-Host "docker недоступен — проверка контейнера пропущена"
    }
}

if ($RequireChannels -and $channelsTotal -eq 0) {
    Write-Host "RESULT: каналы обдува не найдены — физическое apply/restore на этом хосте невозможно."
    exit 1
}
Write-Host ("RESULT: API доступен; channels={0} (physical apply/restore не выполнялся)." -f $channelsTotal)
exit 0
