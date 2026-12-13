# perf_stand_r892.ps1 — R892: матрица prefill/generation для локального стенда.
#
# Зачем: /api/info tokenLatencyMs = duration/tokens и включает prefill; по нему
# нельзя понять, где теряется время. Скрипт шлёт прямые /api/chat и сохраняет
# раздельные prompt_eval_duration / eval_duration / load_duration.
#
# Пример (короткий прогон):
#   pwsh -File scripts/perf_stand_r892.ps1 -Prompts 64,2048,8192 -Outputs 1,64
#
# Полная матрица (долго, часы):
#   -Prompts 64,2048,8192,16384,24576 -Outputs 1,64,256
param(
    [string]$BaseUrl = "http://127.0.0.1:18080",
    [string]$Model = "Ternary-Bonsai-2.5-27B-Q2_0",
    [string]$Token = $env:CPPWORKER_API_TOKEN,
    # Строки, а не int[]: при запуске через `powershell -File -Prompts 64,2048`
    # PowerShell передаёт одну строку; int[] превращал её в 642048.
    [string]$Prompts = "64,2048,8192",
    [string]$Outputs = "1,64",
    [int]$TimeoutSec = 1800,
    [string]$OutDir = "artifacts/perf-r892"
)

$ErrorActionPreference = "Stop"
if (-not (Test-Path $OutDir)) { New-Item -ItemType Directory -Path $OutDir | Out-Null }
$stamp = Get-Date -Format "yyyyMMdd-HHmmss"
$outFile = Join-Path $OutDir "matrix-$stamp.json"
$rows = @()

function Invoke-ChatTiming {
    param([int]$TargetPromptTokens, [int]$NumPredict)
    # Приблизительный размер prompt: повторяем слово "test ". Точный токен-
    # счётчик придёт в prompt_eval_count; важен порядок величины и замер.
    $filler = ("test " * [Math]::Max(1, [int]($TargetPromptTokens / 1.3)))
    $body = @{
        model = $Model
        stream = $true
        messages = @(@{ role = "user"; content = $filler + " Ответь развернуто, не менее 40 слов: зачем нужны тесты?" })
        options = @{ temperature = 0; num_ctx = 32768; num_predict = $NumPredict }
    } | ConvertTo-Json -Depth 8 -Compress
    $tmp = [IO.Path]::GetTempFileName()
    try {
        [IO.File]::WriteAllText($tmp, $body, [Text.UTF8Encoding]::new($false))
        $curlArgs = @("-sS", "--max-time", "$TimeoutSec", "-H", "Content-Type: application/json")
        $resp = & curl.exe @curlArgs --data-binary "@$tmp" "$BaseUrl/api/chat" 2>&1
        $text = ($resp -join "`n")
        $chunks = $text -split "`n" | Where-Object { $_.Trim() } | ForEach-Object { $_ | ConvertFrom-Json }
        $final = $chunks | Where-Object { $_.done } | Select-Object -Last 1
        if (-not $final) { throw "no done chunk" }
        [pscustomobject]@{
            at = (Get-Date).ToString("o")
            target_prompt_tokens = $TargetPromptTokens
            num_predict = $NumPredict
            prompt_eval_count = $final.prompt_eval_count
            prompt_eval_ms = [int64]([double]$final.prompt_eval_duration / 1000000)
            eval_count = $final.eval_count
            eval_ms = [int64]([double]$final.eval_duration / 1000000)
            load_ms = [int64]([double]$final.load_duration / 1000000)
            total_ms = [int64]([double]$final.total_duration / 1000000)
            tokens_per_second = $final.tokens_per_second
            done_reason = $final.done_reason
        }
    }
    finally {
        Remove-Item $tmp -Force -ErrorAction SilentlyContinue
    }
}

$promptSizes = @($Prompts -split ',' | ForEach-Object { [int]$_.Trim() } | Where-Object { $_ -gt 0 })
$outputSizes = @($Outputs -split ',' | ForEach-Object { [int]$_.Trim() } | Where-Object { $_ -gt 0 })
foreach ($p in $promptSizes) {
    foreach ($o in $outputSizes) {
        Write-Host "prompt≈$p output=$o ..." -NoNewline
        try {
            $row = Invoke-ChatTiming -TargetPromptTokens $p -NumPredict $o
            $rows += $row
            Write-Host (" prompt={0} prefill={1}ms eval={2}ms gen={3:N1} tok/s" -f `
                $row.prompt_eval_count, $row.prompt_eval_ms, $row.eval_ms, $row.tokens_per_second)
        }
        catch {
            Write-Host " ERROR: $($_.Exception.Message)"
            $rows += [pscustomobject]@{ at=(Get-Date).ToString("o"); target_prompt_tokens=$p; num_predict=$o; error=$_.Exception.Message }
        }
    }
}

$rows | ConvertTo-Json -Depth 6 | Set-Content -Path $outFile -Encoding UTF8
Write-Host "saved: $outFile"
