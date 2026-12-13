# perf_traces_r892.ps1 — R892/E6: выгрузить последние трассы ходов в таблицу.
#
# Использует GET /api/v1/cppworker/debug/last-turn?all=1. Поля prompt_eval_ms /
# eval_ms / generation_tps появляются в response/summary после выкладки E1.
param(
    [string]$WorkerUrl = "http://127.0.0.1:18092",
    [string]$Token = $env:CPPWORKER_API_TOKEN,
    [string]$OutDir = "artifacts/perf-r892"
)

$ErrorActionPreference = "Stop"
if (-not (Test-Path $OutDir)) { New-Item -ItemType Directory -Path $OutDir | Out-Null }
$headers = @{}
if ($Token) { $headers["X-API-Token"] = $Token }
$resp = Invoke-RestMethod -Uri "$WorkerUrl/api/v1/cppworker/debug/last-turn?all=1" -Headers $headers -TimeoutSec 20
$rows = @()
foreach ($tr in @($resp.traces)) {
    $get = {
        param($stage, $event)
        $s = $tr.stages | Where-Object { $_.stage -eq $stage -and $_.event -eq $event } | Select-Object -Last 1
        if ($s) { return $s }
        return $null
    }
    $h = & $get "history" "received"
    $p = & $get "prompt" "built"
    $r = & $get "turn_reset" "decided"
    $s = & $get "response" "summary"
    $rows += [pscustomobject]@{
        request_id = $tr.request_id
        outcome = $tr.outcome
        started_at = $tr.started_at
        finished_at = $tr.finished_at
        history_messages = if ($h) { $h.fields.messages } else { $null }
        prompt_tokens = if ($p) { $p.fields.prompt_tokens_warning } else { $null }
        prompt_chars = if ($p) { $p.fields.prompt_chars } else { $null }
        reset_action = if ($r) { $r.outcome } else { $null }
        reset_reason = if ($r) { $r.fields.reason } else { $null }
        prompt_eval_ms = if ($s) { $s.fields.prompt_eval_ms } else { $null }
        eval_ms = if ($s) { $s.fields.eval_ms } else { $null }
        load_ms = if ($s) { $s.fields.load_ms } else { $null }
        total_ms = if ($s) { $s.fields.total_ms } else { $null }
        generation_tps = if ($s) { $s.fields.generation_tps } else { $null }
        prefill_share_pct = if ($s) { $s.fields.prefill_share_pct } else { $null }
        generated_tokens = if ($s) { $s.fields.generated_tokens } else { $null }
        done_reason = if ($s) { $s.fields.done_reason } else { $null }
    }
}
$stamp = Get-Date -Format "yyyyMMdd-HHmmss"
$json = Join-Path $OutDir "traces-$stamp.json"
$csv = Join-Path $OutDir "traces-$stamp.csv"
$rows | ConvertTo-Json -Depth 8 | Set-Content -Path $json -Encoding UTF8
$rows | Export-Csv -Path $csv -NoTypeInformation -Encoding UTF8
Write-Host "saved: $json"
Write-Host "saved: $csv"
$rows | Format-Table request_id,outcome,history_messages,prompt_tokens,reset_action,prompt_eval_ms,eval_ms,generation_tps,prefill_share_pct,generated_tokens -AutoSize
