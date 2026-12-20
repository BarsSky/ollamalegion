#Requires -Version 7.0
<#
.SYNOPSIS
  P2 llama.cpp RPC: проверка, что роли main+donor дают исполнимый sharded
  (R1013/R1014/R1024/R1027/R1028) на живом двухузловом стенде.

.DESCRIPTION
  Скрипт только читает GET /api/v1/placement?model=<model> и проверяет:
    - derivedGroups содержит группу rpc-<master> (роль-производная, не
      требуется ручная запись balancing.backendGroups[]);
    - в группе есть master и worker (донор), группа собрана;
    - решение для модели — sharded, не degraded, с тем же groupId.
  Запрос к модели не отправляется; это проверка готовности транспорта и
  планировщика. Для живой генерации используйте штатный клиентский путь.

.PARAMETER BalancerUrl
  Адрес admin-API балансера (по умолчанию http://127.0.0.1:18081).

.PARAMETER Token
  X-API-Token; по умолчанию берётся из CPPWORKER_API_TOKEN.

.PARAMETER Model
  Имя модели, для которой ожидается sharded по ролям (как в /api/models).

.EXAMPLE
  pwsh -File scripts/p2-rpc-role-smoke.ps1 -Model qwen3-32b
#>
param(
    [string]$BalancerUrl = 'http://127.0.0.1:18081',
    [string]$Token = $env:CPPWORKER_API_TOKEN,
    [Parameter(Mandatory = $true)][string]$Model
)

$ErrorActionPreference = 'Stop'

function Fail([string]$Message) {
    Write-Host "FAIL: $Message" -ForegroundColor Red
    exit 1
}

if (-not $Token) {
    Fail 'Token пуст: задайте -Token или CPPWORKER_API_TOKEN в окружении'
}
if (-not $Model.Trim()) {
    Fail 'Model пуст'
}

$base = $BalancerUrl.TrimEnd('/')
$uri = "$base/api/v1/placement?model=$([uri]::EscapeDataString($Model.Trim()))"
try {
    $resp = Invoke-RestMethod -Uri $uri -Headers @{ 'X-API-Token' = $Token } -TimeoutSec 20
} catch {
    Fail "GET $uri не удался: $($_.Exception.Message)"
}

$derived = @($resp.derivedGroups)
if ($derived.Count -eq 0) {
    Fail 'derivedGroups пуст: main/donor роли не дали RPC-группу (проверьте RPCEnabled мастера и rpc-server доноров)'
}
$group = $derived | Where-Object { $_.id -like 'rpc-*' } | Select-Object -First 1
if (-not $group) {
    Fail "в derivedGroups нет группы rpc-*: $($derived | ForEach-Object { $_.id } | Join-String -Separator ', ')"
}
$members = @($group.members)
$master = @($members | Where-Object { $_.role -eq 'master' })
$workers = @($members | Where-Object { $_.role -eq 'worker' })
if ($master.Count -ne 1 -or $workers.Count -lt 1) {
    Fail "группа $($group.id): master=$($master.Count), worker=$($workers.Count)"
}

$decision = $resp.decision
if (-not $decision) {
    Fail 'в ответе нет decision для модели'
}
if ($decision.strategy -ne 'sharded') {
    Fail "decision.strategy=$($decision.strategy), ожидалось sharded"
}
if ($decision.degraded) {
    Fail "decision.degraded=true: $($decision.reason)"
}
if ($decision.groupId -ne $group.id) {
    Fail "decision.groupId=$($decision.groupId), ожидалась группа $($group.id)"
}

Write-Host "OK: model=$($Model.Trim()) group=$($group.id) members=$($members.Count) strategy=$($decision.strategy)" -ForegroundColor Green
Write-Host "  master=$($master[0].backendId) workers=$((($workers | ForEach-Object { $_.backendId }) -join ','))"
