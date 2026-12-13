# perf_prefix_r892.ps1 — R892/E4: переиспользуется ли префикс на текущей модели.
#
# Отправляет ОДИН И ТОТ ЖЕ prompt несколько раз и сравнивает
# prompt_eval_duration. Если второй/третий вызов заметно быстрее — prefix
# reuse работает; если одинаково — каждый ход платит полный prefill.
param(
    [string]$BaseUrl = "http://127.0.0.1:18080",
    [string]$Model = "Ternary-Bonsai-2.5-27B-Q2_0",
    [string]$Token = $env:CPPWORKER_API_TOKEN,
    [int]$PrefixTokens = 8192,
    [int]$Runs = 3,
    [int]$TimeoutSec = 1800,
    [string]$OutDir = "artifacts/perf-r892"
)

$ErrorActionPreference = "Stop"
if (-not (Test-Path $OutDir)) { New-Item -ItemType Directory -Path $OutDir | Out-Null }
$stamp = Get-Date -Format "yyyyMMdd-HHmmss"
$outFile = Join-Path $OutDir "prefix-$stamp.json"
$filler = ("cache prefix test " * [Math]::Max(1, [int]($PrefixTokens / 3)))
$body = @{
    model = $Model
    stream = $true
    messages = @(@{ role = "user"; content = "Ответь одним словом: OK. " + $filler })
    options = @{ temperature = 0; num_ctx = 32768; num_predict = 4 }
} | ConvertTo-Json -Depth 8 -Compress
$tmp = [IO.Path]::GetTempFileName()
[IO.File]::WriteAllText($tmp, $body, [Text.UTF8Encoding]::new($false))
$rows = @()
try {
    for ($i = 1; $i -le $Runs; $i++) {
        $curlArgs = @("-sS", "--max-time", "$TimeoutSec", "-H", "Content-Type: application/json")
        $resp = & curl.exe @curlArgs --data-binary "@$tmp" "$BaseUrl/api/chat" 2>&1
        $chunks = ($resp -join "`n") -split "`n" | Where-Object { $_.Trim() } | ForEach-Object { $_ | ConvertFrom-Json }
        $final = $chunks | Where-Object { $_.done } | Select-Object -Last 1
        if (-not $final) { throw "run ${i}: no done chunk" }
        $row = [pscustomobject]@{
            run = $i
            prompt_eval_count = $final.prompt_eval_count
            prompt_eval_ms = [int64]([double]$final.prompt_eval_duration / 1000000)
            eval_count = $final.eval_count
            eval_ms = [int64]([double]$final.eval_duration / 1000000)
            load_ms = [int64]([double]$final.load_duration / 1000000)
            total_ms = [int64]([double]$final.total_duration / 1000000)
            tokens_per_second = $final.tokens_per_second
        }
        $rows += $row
        Write-Host ("run {0}: prefill={1} ms ({2} tok), eval={3} ms, load={4} ms" -f $row.run, $row.prompt_eval_ms, $row.prompt_eval_count, $row.eval_ms, $row.load_ms)
    }
}
finally {
    Remove-Item $tmp -Force -ErrorAction SilentlyContinue
    $rows | ConvertTo-Json -Depth 6 | Set-Content -Path $outFile -Encoding UTF8
    Write-Host "saved: $outFile"
}
