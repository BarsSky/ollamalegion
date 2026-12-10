# verify-a10-r864.ps1 — приёмка R864 на стенде A10 по диагностическому архиву.
#
# Назначение: оператор запускает сессию (лучше ту же, что давала «логические
# повторы»), снимает архив `GET /api/v1/diag/bundle` (WebUI: «Диагностика» ->
# скачать) и проверяет ЭТИМ скриптом, что повторные ходы больше не появляются по
# внутренним причинам R864. Стенд сам скрипт не трогает: только читает ZIP.
#
# Что проверяется:
#   1. идентичность llama.cpp из образа (llama_build_source=ldflags, mismatch=false,
#      env_ignored не true) — предупреждение, не отказ: старый воркер это не R864;
#   2. R838 больше не сжимает внутри активной цепочки: все события обязаны иметь
#      boundary=last_user_turn и tool_results=kept_verbatim, маркера «получи
#      заново» быть не должно;
#   3. 409 на tool-ходе больше не отклоняется: refused=true с reason
#      assistant_modified — НОВЫЙ дефект (agent_tools_r864 должен пропускать);
#   4. 503+Retry-After на «пустом» reload не выдумывается: событий
#      «reload skipped…window would not change» быть не должно; взамен
#      «окно уже покрывает цель — перезагрузка не нужна»;
#   5. счётчики для отчёта: ходы/статусы/длительности, R758 late-first-byte,
#      повторы по таймауту (repeat_count), generated_tokens, done_reason.
#
# Использование:
#   powershell -NoProfile -File scripts/verify-a10-r864.ps1 -Bundle C:\path\diag.zip
#   powershell -NoProfile -File scripts/verify-a10-r864.ps1 -Dir C:\path\extracted
# Код возврата: 0 — новые дефекты не найдены, 1 — найдено (см. FAIL).

[CmdletBinding()]
param(
    [string]$Bundle = '',
    [string]$Dir = ''
)

$ErrorActionPreference = 'Stop'
$fail = @()
$warn = @()

function Section([string]$t) { Write-Host ''; Write-Host "=== $t ===" -ForegroundColor Cyan }

if (-not $Dir) {
    if (-not $Bundle) { throw 'укажите -Bundle <zip> или -Dir <распакованный архив>' }
    $tmp = Join-Path $env:TEMP ('a10-r864-' + (Get-Date -Format 'HHmmss'))
    New-Item -ItemType Directory -Force -Path $tmp | Out-Null
    Expand-Archive -Path $Bundle -DestinationPath $tmp -Force
    $Dir = $tmp
}

# R864: в архиве воркеры лежат вложенными bundle.zip — распаковываем их,
# иначе логи воркера не находятся и проверка R838/reasoning молчит.
$bundles = @(Get-ChildItem $Dir -Recurse -Filter '*.bundle.zip')
if ($bundles.Count -gt 0) {
    $sub = Join-Path $Dir '_bundles'
    New-Item -ItemType Directory -Force -Path $sub | Out-Null
    foreach ($b in $bundles) {
        Expand-Archive -Path $b.FullName -DestinationPath (Join-Path $sub $b.BaseName) -Force
    }
}

# --- балансер ---------------------------------------------------------------
$balJson = Join-Path $Dir 'balancer-logs.json'
if (-not (Test-Path $balJson)) { foreach ($p in (Get-ChildItem $Dir -Recurse -Filter 'balancer-logs.json' | Select-Object -First 1)) { $balJson = $p.FullName } }
Section 'Балансер: ходы, статусы, повторы'
if (Test-Path $balJson) {
    $logs = Get-Content $balJson -Raw | ConvertFrom-Json
    $chat = @($logs | Where-Object { $_.message -eq 'request trace' -and $_.fields.path -eq '/api/chat' })
    $byStatus = $chat | Group-Object { [string]$_.fields.status } | ForEach-Object { "$($_.Name):$($_.Count)" }
    $durs = $chat | ForEach-Object { [double]$_.fields.duration_ms } | Sort-Object
    $fb = $chat | ForEach-Object { [double]$_.fields.first_byte_ms } | Where-Object { $_ -gt 0 } | Sort-Object
    $p = { param($arr, $q) if ($arr.Count -eq 0) { 0 } else { $arr[[int][Math]::Min($arr.Count - 1, [Math]::Floor($arr.Count * $q))] } }
    "ходов: $($chat.Count); статусы: $($byStatus -join ', ')"
    "длительность, мс: p50=$(& $p $durs 0.5) p90=$(& $p $durs 0.9) max=$(if($durs.Count){$durs[-1]}else{0})"
    "first_byte, мс: p50=$(& $p $fb 0.5) max=$(if($fb.Count){$fb[-1]}else{0})"
    $late = @($logs | Where-Object { $_.message -like 'R758*' })
    $repeats = @($logs | Where-Object { $_.message -like '*повторил ход*' -or $_.fields.repeat_count })
    "R758 (первый байт поздно): $($late.Count); повторов по таймауту: $($repeats.Count)"
    $refused = @($logs | Where-Object { $_.message -like 'R765*' -and $_.fields.refused -eq $true })
    $modTool = @($refused | Where-Object { $_.fields.reason -eq 'assistant_modified' })
    if ($modTool.Count -gt 0) {
        $fail += "409 assistant_modified на tool-ходе: $($modTool.Count) (R864 должен обслуживать без отказа)"
    }
    $s503 = @($chat | Where-Object { [string]$_.fields.status -eq '503' })
    if ($s503.Count -gt 0) { $warn += "503 на /api/chat: $($s503.Count) — проверьте причину в строках request failed at stage" }
} else {
    $fail += 'в архиве нет balancer-logs.json'
}

# --- воркер A10 -------------------------------------------------------------
Section 'Воркер A10: идентичность, история, reasoning'
$workerLogs = @(Get-ChildItem $Dir -Recurse -Filter 'logs.txt' | Where-Object { $_.FullName -notmatch 'balancer' })
if ($workerLogs.Count -eq 0) { $warn += 'в архиве нет logs.txt воркера' }
foreach ($wl in $workerLogs) {
    $lines = Get-Content $wl.FullName
    $sum = @($lines | Select-String -Pattern 'stream response summary')
    if ($sum.Count -eq 0) { continue }
    "воркер $($wl.Directory.Name): ходов с сводкой: $($sum.Count)"
    $reasons = $sum | ForEach-Object { ($_.Line -split 'done_reason=')[1].Split(' ')[0] } | Group-Object | ForEach-Object { "$($_.Name):$($_.Count)" }
    "done_reason: $($reasons -join ', ')"
    $gen = $sum | ForEach-Object { [int](($_.Line -split 'generated_tokens=')[1].Split(' ')[0]) }
    "generated_tokens: total=$(($gen | Measure-Object -Sum).Sum), avg=$([math]::Round(($gen | Measure-Object -Average).Average))"
    $rsn = @($lines | Select-String -Pattern 'reasoning_sent=false').Count
    "reasoning_sent=false: $rsn (в R864 это ожидаемо: эхо по умолчанию выключено)"
    $r838 = @($lines | Select-String -Pattern 'R838')
    $newBoundary = @($r838 | Where-Object { $_.Line -match 'boundary=last_user_turn' -and $_.Line -match 'tool_results=kept_verbatim' })
    $oldStyle = @($r838 | Where-Object { $_.Line -match 'keep_last_calls=' })
    $refetch = @($lines | Select-String -Pattern 'получи его заново')
    "R838 событий: $($r838.Count); с новым контрактом: $($newBoundary.Count); со старым (keep_last_calls): $($oldStyle.Count)"
    if ($oldStyle.Count -gt 0) { $fail += "R838 работает по-старому (keep_last_calls) — на узле старый образ cppworker" }
    if ($refetch.Count -gt 0) { $fail += "найдено 'получи его заново' ($($refetch.Count)) — старый R838, повторы вернутся" }
    if ($r838.Count -gt 0 -and $newBoundary.Count -lt $r838.Count) { $fail += 'часть R838 без boundary=last_user_turn/tool_results=kept_verbatim' }
    $skipSuccess = @($lines | Select-String -Pattern 'окно уже покрывает цель').Count
    $skipOld = @($lines | Select-String -Pattern 'reload skipped').Count
    "reload: skip-success(R864)=$skipSuccess; старый 'reload skipped'=$skipOld"
    if ($skipOld -gt 0) { $fail += "старая реакция на 'reload skipped' ($skipOld) — на узле/балансере старый образ" }
}

# --- R867: структурный разбор ответа ----------------------------------------
Section 'R867: структурный разбор ответа (chat template + PEG)'
$parseActive = 0; $parseFallback = 0; $sealedActive = 0; $lostText = 0; $oldImage = 0
$fallbackReasons = @{}
foreach ($wl in $workerLogs) {
    $lines = Get-Content $wl.FullName
    foreach ($ln in @($lines | Select-String -Pattern 'stream response summary')) {
        $line = $ln.Line
        # R867: структурный разбор живёт на tools-пути. Сводка "(no tools)" его
        # полей не несёт по определению, поэтому «старым образом» не считается —
        # иначе обычный чат через OpenWebUI давал бы ложное предупреждение.
        if ($line -match '\(no tools\)') { continue }
        if ($line -notmatch 'chat_parse=') { $oldImage++; continue }
        $parsed = $line -match 'chat_parse=true'
        if ($parsed) { $parseActive++ } else { $parseFallback++ }
        if ($line -match 'chat_parse_fallback=([^ ]+)') {
            $r = $Matches[1]
            if (-not $fallbackReasons.ContainsKey($r)) { $fallbackReasons[$r] = 0 }
            $fallbackReasons[$r]++
        }
        if ($parsed -and $line -match 'content_sealed=true') { $sealedActive++ }
        $streamed = 0; $finalLen = 0; $rawLen = 0; $reasonChars = 0
        $toolCalls = 0
        if ($line -match 'streamed_content_bytes=(\d+)') { $streamed = [int]$Matches[1] }
        if ($line -match 'final_content_len=(\d+)') { $finalLen = [int]$Matches[1] }
        if ($line -match 'raw_len=(\d+)') { $rawLen = [int]$Matches[1] }
        if ($line -match 'reasoning_chars_raw=(\d+)') { $reasonChars = [int]$Matches[1] }
        if ($line -match ' tool_calls=(\d+)') { $toolCalls = [int]$Matches[1] }
        # R869 (2026-12-10): на структурном пути считать потерянным только
        # ВИДИМЫЙ текст, который должен был уйти клиенту.
        #
        # Живой архив A10 (три среза 07:27/07:41/09:58): проверка дала 39
        # «потерь текста», хотя все они — ходы, где модель выдала reasoning и
        # tool_call: content честно пуст, вызов доставлен. Старый счётчик брал
        # reasoning_chars_raw (текстовый парсер), а структурный путь кладёт весь
        # вывод в chat_parse_reasoning_bytes. В итоге приёмка показывала дефект,
        # которого нет, и маскировала настоящие.
        if ($toolCalls -gt 0 -or $line -match 'done_reason=tool_calls') { continue }
        if ($parsed -and $line -match 'chat_parse_reasoning_bytes=(\d+)') {
            $reasonChars = [int]$Matches[1]
        }
        # Живой дефект A10: видимый текст сгенерирован, но клиенту ушло ~2 байта.
        if (($streamed + $finalLen) -lt 16 -and ($rawLen - $reasonChars) -gt 200) { $lostText++ }
    }
}
"структурный разбор: активен=$parseActive, фолбэк=$parseFallback, сводок без chat_parse (старый образ)=$oldImage"
if ($fallbackReasons.Count -gt 0) {
    "причины фолбэка: " + (($fallbackReasons.GetEnumerator() | ForEach-Object { "$($_.Key):$($_.Value)" }) -join ', ')
}
$markup = @($workerLogs | ForEach-Object { Get-Content $_.FullName } | Select-String -Pattern 'chat_parse_markup_in_content|разметка вызова в content').Count
$recovered = @($workerLogs | ForEach-Object { Get-Content $_.FullName } | Select-String -Pattern 'call_recovered|восстановлен из текста').Count
$unrecovered = @($workerLogs | ForEach-Object { Get-Content $_.FullName } | Select-String -Pattern 'markup_unrecovered|не восстановлена как вызов').Count
"незакрытые блоки вызова: маркер=$markup, восстановлено=$recovered, без восстановления=$unrecovered"
if ($oldImage -gt 0) { $warn += "сводок без chat_parse=$oldImage — часть узлов на образе до R867" }
if ($parseFallback -gt 0 -and $parseActive -eq 0) { $fail += "структурный разбор ни разу не включился ($parseFallback фолбэков) — проверьте chat_parse_fallback" }
if ($sealedActive -gt 0) { $fail += "content_sealed=true на структурном пути ($sealedActive ходов) — противоречие R867" }
if ($lostText -gt 0) { $fail += "потерян видимый текст: $lostText ходов с streamed+final<16 при живом выводе (дефект A10)" }
if ($unrecovered -gt 0) { $warn += "$unrecovered ходов с нераспознанной разметкой вызова — смотрите chat_parse_markup_unrecovered" }

# --- идентичность -----------------------------------------------------------
Section 'Идентичность llama.cpp'
$infos = @(Get-ChildItem $Dir -Recurse -File | Where-Object { ($_.Name -eq 'info.json' -or $_.Name -like '*.info.json') -and $_.FullName -notmatch '_bundles' } | Where-Object { $_.FullName -notmatch '\\(imageworker|IM-)' })
foreach ($i in $infos) {
    try { $j = Get-Content $i.FullName -Raw | ConvertFrom-Json } catch { continue }
    if (-not $j.llama_build) { continue }
    "  $($i.Directory.Name): llama_build=$($j.llama_build) source=$($j.llama_build_source) env_ignored=$($j.llama_build_env_ignored) mismatch=$($j.llama_build_mismatch)"
    if ($j.llama_build_mismatch -eq $true) { $fail += "llama_build_mismatch=true у $($i.Directory.Name)" }
    if ($j.llama_build_source -and $j.llama_build_source -ne 'ldflags') { $warn += "$($i.Directory.Name): llama_build_source=$($j.llama_build_source) (ожидался ldflags)" }
    if ($j.llama_build_env_ignored -eq $true) { $warn += "$($i.Directory.Name): задан рантайм-CPPWORKER_LLAMA_BUILD (игнорируется) — удалите из env узла" }
}

# --- итог -------------------------------------------------------------------
Write-Host ''
foreach ($w in $warn) { Write-Host "WARN  $w" -ForegroundColor Yellow }
if ($fail.Count -gt 0) {
    Write-Host "FAIL: новых дефектов R864 найдено $($fail.Count)" -ForegroundColor Red
    foreach ($f in $fail) { Write-Host "  - $f" -ForegroundColor Red }
    exit 1
}
Write-Host 'OK: признаков повторов R864 не найдено (см. счётчики выше)' -ForegroundColor Green
exit 0