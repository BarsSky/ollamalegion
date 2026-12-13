# perf_rpc_link_r892.ps1 — R892/E3: сравнить путь до RPC-донора.
#
# Проверяет 8 МиБ с /api/rpc-link-probe:
#   1) с Windows-хоста;
#   2) из контейнера балансера;
#   3) из контейнера cppworker;
#   4) из контейнера с --network host.
# Это показывает, где именно теряется канал: LAN, Docker/WSL NAT или VM.
param(
    [string]$DonorHost = "192.168.13.34",
    [int]$ProbeBytes = 8388608,
    [string]$Token = $env:CPPWORKER_API_TOKEN,
    [string]$BalancerContainer = "ol-stack-balancer",
    [string]$WorkerContainer = "ol-stack-cppworker-gpu",
    [string]$BalancerImage = "ollama-legion/balancer:r886-local",
    [string]$OutDir = "artifacts/perf-r892"
)

$ErrorActionPreference = "Stop"
if (-not (Test-Path $OutDir)) { New-Item -ItemType Directory -Path $OutDir | Out-Null }
# Без ?bytes=: PowerShell/long-path transport sometimes splits the query;
# обработчик отдаёт 8 МиБ по умолчанию, этого достаточно для сравнения.
$probeUrl = "http://" + $DonorHost + ":18092/api/rpc-link-probe"
$rows = @()

function Add-Probe([string]$name, [scriptblock]$fn) {
    try {
        $r = & $fn
        $rows += [pscustomobject]@{ name = $name; result = $r }
        Write-Host ("{0}: {1}" -f $name, $r)
    }
    catch {
        $rows += [pscustomobject]@{ name = $name; error = $_.Exception.Message }
        Write-Host ("{0}: ERROR {1}" -f $name, $_.Exception.Message)
    }
}

Add-Probe "host-windows" {
    $out = [IO.Path]::GetTempFileName()
    try {
        $sw = [Diagnostics.Stopwatch]::StartNew()
        & curl.exe -sS --max-time 60 -H "X-API-Token: $Token" -o $out $probeUrl
        $sw.Stop()
        $len = (Get-Item $out).Length
        "bytes=$len time=$([math]::Round($sw.Elapsed.TotalSeconds,2))s mbps=$([math]::Round(($len*8)/($sw.Elapsed.TotalSeconds*1e6),1))"
    }
    finally { Remove-Item $out -Force -ErrorAction SilentlyContinue }
}
Add-Probe "balancer-container" {
    & docker exec $BalancerContainer curl -sS --max-time 60 -o /dev/null --write-out "bytes=%{size_download} time=%{time_total}s speed=%{speed_download}B/s" $probeUrl
}
Add-Probe "worker-container" {
    & docker exec $WorkerContainer curl -sS --max-time 60 -o /dev/null --write-out "bytes=%{size_download} time=%{time_total}s speed=%{speed_download}B/s" $probeUrl
}
Add-Probe "host-network-container" {
    & docker run --rm --network host --entrypoint curl $BalancerImage -sS --max-time 60 -o /dev/null --write-out "bytes=%{size_download} time=%{time_total}s speed=%{speed_download}B/s" $probeUrl
}

$stamp = Get-Date -Format "yyyyMMdd-HHmmss"
$file = Join-Path $OutDir "rpc-link-$stamp.json"
$rows | ConvertTo-Json -Depth 5 | Set-Content -Path $file -Encoding UTF8
Write-Host "saved: $file"
