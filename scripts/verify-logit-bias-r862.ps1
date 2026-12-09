# verify-logit-bias-r862.ps1 — R862 (2026-12-07)
#
# ЖИВАЯ ПРОВЕРКА logit_bias. До R862 поле принималось OpenAI-поверхностью и
# терялось: в логе было однократное «принимается, но не применяется», модель
# генерировала свободно. Теперь смещения идут в llama_sampler_init_logit_bias.
#
# Проверка не требует знать id произвольных токенов: используется EOT Qwen
# (`<|im_end|>`, id 151645). Смещение +100 на нём обрывает генерацию сразу,
# -100 — запрещает остановку, и модель пишет до num_predict (done_reason=length).
#
# Запуск: powershell -NoProfile -ExecutionPolicy Bypass -File .\verify-logit-bias-r862.ps1

$ErrorActionPreference = 'Stop'
$token = 'changeme-bundled-with-agent-token'
$cpp = 'http://localhost:18092'
$model = 'Qwen3-4B-Instruct-2507-Q4_K_M'
$eot = '151645'

$ok = 0
$fail = 0
function Check($name, $cond, $detail) {
    if ($cond) { $script:ok++; Write-Host "  OK  $name" -ForegroundColor Green }
    else { $script:fail++; Write-Host "  FAIL $name — $detail" -ForegroundColor Red }
}

function Chat($extra) {
    $body = @{
        model    = $model
        stream   = $false
        messages = @(@{ role = 'user'; content = 'Say the capital of France in one word.' })
        options  = @{ temperature = 0; num_predict = 8 }
    }
    foreach ($k in $extra.Keys) { $body[$k] = $extra[$k] }
    $headers = @{ 'X-API-Token' = $token }
    return Invoke-RestMethod -Method Post -Uri "$cpp/api/chat" -Headers $headers -ContentType 'application/json' -Body ($body | ConvertTo-Json -Depth 8) -TimeoutSec 300
}

Write-Host "R862: logit_bias — живая проверка (EOT $eot)" -ForegroundColor Cyan

$load = Invoke-RestMethod -Method Post -Uri "$cpp/api/models/load?wait=true&waitTimeoutSec=600" -Headers @{'X-API-Token'=$token} -ContentType 'application/json' -Body (@{name=$model;contextSize=4096}|ConvertTo-Json) -TimeoutSec 900
Check 'модель загружена' ($load.status -eq 'loaded' -or $load.status -eq 'already_loaded') ($load | ConvertTo-Json -Compress)

# Контроль: без смещений модель отвечает и останавливается сама.
$ctrl = Chat @{}
$ctrlText = ($ctrl.message.content -replace '\s+', ' ').Trim()
Write-Host ("  без смещений: '{0}' eval={1} done={2}" -f $ctrlText, $ctrl.eval_count, $ctrl.done_reason) -ForegroundColor DarkGray
Check 'контроль: ответ есть и done=stop' ($ctrlText.Length -gt 0 -and $ctrl.done_reason -eq 'stop') "text='$ctrlText' done=$($ctrl.done_reason)"

# +100 на EOT = немедленная остановка: контента нет, генерация не пошла.
$pos = Chat @{ logit_bias = @{ $eot = 100 } }
$posText = ($pos.message.content -replace '\s+', ' ').Trim()
Write-Host ("  EOT +100: '{0}' eval={1} done={2}" -f $posText, $pos.eval_count, $pos.done_reason) -ForegroundColor DarkGray
Check 'EOT +100 обрывает генерацию' ($posText.Length -eq 0 -and [int]$pos.eval_count -le 1) "text='$posText' eval=$($pos.eval_count)"

# -100 на EOT = остановка запрещена: модель пишет до num_predict.
$neg = Chat @{ logit_bias = @{ $eot = -100 } }
$negText = ($neg.message.content -replace '\s+', ' ').Trim()
Write-Host ("  EOT -100: '{0}' eval={1} done={2}" -f $negText, $neg.eval_count, $neg.done_reason) -ForegroundColor DarkGray
Check 'EOT -100 не даёт остановиться (done=length)' ($neg.done_reason -eq 'length' -and [int]$neg.eval_count -ge 2) "text='$negText' eval=$($neg.eval_count) done=$($neg.done_reason)"
Check 'смещения меняют вывод (контроль ≠ -100)' ($negText -ne $ctrlText) 'вывод не изменился — смещение не применено'

# Невалидный ключ не роняет запрос, а отбрасывается.
$bad = Chat @{ logit_bias = @{ 'not-a-token' = 10 } }
$badText = ($bad.message.content -replace '\s+', ' ').Trim()
Check 'невалидный ключ не отклоняет запрос' ($badText.Length -gt 0) "text='$badText'"

try { Invoke-RestMethod -Method Post -Uri ("$cpp/api/models/unload?name=" + [uri]::EscapeDataString($model) + '&force=true') -Headers @{'X-API-Token'=$token} -TimeoutSec 120 | Out-Null } catch { }

Write-Host ""
if ($fail -eq 0) { Write-Host "R862 logit_bias: OK ($ok checks)" -ForegroundColor Green; exit 0 }
Write-Host "R862 logit_bias: FAILED ($fail из $($ok + $fail))" -ForegroundColor Red
exit 1
