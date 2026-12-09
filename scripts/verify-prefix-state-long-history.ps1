# verify-prefix-state-long-history.ps1 — R862 (2026-12-07)
#
# ЖИВАЯ ПРОВЕРКА КЭША prefix-state на длинной агентской истории (локальный
# аналог стенда A10, где в архиве 2026-12-07 кэш не работал вовсе).
#
# ЧТО ПРОВЕРЯЕТСЯ.
#   1. При PREFIX_STATE=1 auto-сжатие истории R838 выключено, префикс стабилен —
#      снимок состояния восстанавливается (restore_hits > 0).
#   2. Префикс реально переиспользуется: reused_tokens растёт от хода к ходу, а
#      prefill каждого следующего хода короче/быстрее первого.
#   3. Счётчики берутся из /api/infer/metrics.totals.prefix_state — тех же имён,
#      что смотрит оператор на стенде.
#
# Запуск:
#   powershell -NoProfile -ExecutionPolicy Bypass -File .\verify-prefix-state-long-history.ps1
#
# Требует: локальный cppworker :18092 (образ с llama.cpp b12969), модель
# Qwen3.8-9B на диске. Окно 8192 — как на стенде для 9B.

$ErrorActionPreference = 'Stop'
$token = 'changeme-bundled-with-agent-token'
$cpp = 'http://localhost:18092'
$model = 'Qwen3.8-9B-Distill-uncensored-heretic.Q4_K_M'
$turns = 6
$ctx = 8192

$ok = 0
$fail = 0
function Check($name, $cond, $detail) {
    if ($cond) { $script:ok++; Write-Host "  OK  $name" -ForegroundColor Green }
    else { $script:fail++; Write-Host "  FAIL $name — $detail" -ForegroundColor Red }
}

function Invoke-Api($method, $url, $body) {
    $headers = @{ 'X-API-Token' = $token }
    $params = @{ Method = $method; Uri = $url; Headers = $headers; TimeoutSec = 1800 }
    if ($body -ne $null) {
        $params.ContentType = 'application/json'
        # ConvertTo-Json по умолчанию режет глубину до 2 — для messages/options
        # нужна глубина 10.
        $params.Body = ($body | ConvertTo-Json -Depth 10)
    }
    return Invoke-RestMethod @params
}

function Get-PrefixState() {
    $m = Invoke-Api 'GET' "$cpp/api/infer/metrics" $null
    return $m.totals.prefix_state
}

# Стабильный «контекст проекта» — аналог system+tools у агента. Он НЕ меняется
# между ходами: именно неизменный длинный префикс и должен переиспользоваться
# (~2 КБ текста, чтобы эффект кэша был измеримым, но прогон — быстрым).
$stableContext = @"
OllamaLegion — распределённая система инференса на llama.cpp. Балансер принимает
запросы по Ollama- и OpenAI-совместимым поверхностям, проверяет окно контекста и
ресурсы, выбирает воркер и при необходимости перезагружает модель с большим n_ctx.
Воркер cppworker держит модель в VRAM, обслуживает чат, генерацию, embeddings и
vision, публикует /api/models с фактическими параметрами загрузки и /api/infer/metrics
со счётчиками: requests, tokens, cancelled, prefix_state (saves, restores,
restore_hits, restore_misses, reused_tokens, bytes, save_ms, restore_ms, ошибки).
RPC-раскладка позволяет мастеру вынести часть слоёв на донора через rpc-server на
порту 50052; мастер и донор обязаны быть собраны из одного коммита llama.cpp и
одной версии протокола, иначе llama.cpp завершает процесс аварийно. Поэтому
балансер сначала поднимает собственный узел донора, проверяет running и listening,
сверяет версии, и только потом отдаёт адрес мастеру. Prefix-state хранит снимок
состояния последовательности: при точном совпадении префикса промпта prefill
следующего хода заменяется восстановлением снимка, что сокращает время до первого
токена на длинной агентской истории. Сжатие старых сообщений меняет префикс и
делает точное совпадение невозможным — поэтому при включённом prefix-state
автоматическое сжатие истории отключается. Модели хранятся в /app/models, веса,
разбитые на несколько shard-файлов, загружаются по первому файлу, размер считается
суммой частей. KV-cache можно квантовать в q8_0 или q4_0, чтобы освободить VRAM для
большего окна. Параметры загрузки задаются профилем модели: окно на клиента, число
слотов, тип KV-cache, число слоёв на GPU, расширенные параметры llama.cpp (n_ubatch,
load_mode, offload_kqv, op_offload, kv_unified, swa_full, n_rs_seq, ctx_type,
pooling_type, rope и yarn). WebUI — единая точка управления: карточка модели с
профилем и расширенными параметрами, страница настроек, диагностика, монитор
нагрузки, страница шаблонов. Диагностический архив собирает identity.json обоих
сервисов, env.json, версии llama.cpp и RPC-протокола, состояние узлов, счётчики
prefix_state и последние ошибки загрузки. Оператор видит фактически применённые
параметры и может отличить «сохранено в профиле» от «применено на инстансе».
"@

Write-Host "R862: prefix-state на длинной истории ($turns ходов, $model)" -ForegroundColor Cyan

# Чистое состояние: выгружаем модель, чтобы счётчики были только этого прогона.
try { Invoke-Api 'POST' ("$cpp/api/models/unload?name=" + [uri]::EscapeDataString($model) + '&force=true') $null | Out-Null } catch { }

$s0 = Get-PrefixState
Write-Host ("  старт: enabled={0} saves={1} restores={2}" -f $s0.enabled, $s0.saves, $s0.restores) -ForegroundColor DarkGray

# Загрузка с окном 8192 и q8_0 KV — как на стенде для 9B.
$load = Invoke-Api 'POST' "$cpp/api/models/load?wait=true&waitTimeoutSec=900" @{
    name        = $model
    contextSize = $ctx
    kvCacheType = 'q8_0'
    gpuLayers   = -1
    parallel    = 1
}
Check 'модель загружена' ($load.status -eq 'loaded' -or $load.status -eq 'already_loaded') ($load | ConvertTo-Json -Compress)
Check 'prefix_state включён в воркере' ($s0.enabled -eq $true) "enabled=$($s0.enabled)"

# Агентская история: неизменный системный контекст + растущий диалог. Старая
# часть НЕ меняется от хода к ходу — именно это ломал R838(auto-сжатие).
$messages = @(
    @{ role = 'system'; content = $stableContext + ' Отвечай коротко: одно предложение, без списков.' }
)
$facts = @(
    'Проект называется OllamaLegion и состоит из балансера и воркеров llama.cpp.',
    'Модели лежат в каталоге /app/models внутри контейнера cppworker.',
    'Порт воркера по умолчанию 18092, балансера 18080, WebUI 18083.',
    'RPC-узел раскладки слушает порт 50052 и требует совпадения протокола.',
    'Prefix-state хранит снимок состояния последовательности и восстанавливает его при точном префиксе.',
    'Сжатие истории меняет старую часть промпта и поэтому ломает точное совпадение префикса.'
)
$questions = @(
    'Как называется проект?',
    'Где лежат модели?',
    'Какой порт у воркера?',
    'Какой порт у RPC-узла?',
    'Что хранит prefix-state?',
    'Почему сжатие истории ломает кэш?'
)

$perTurn = @()
for ($i = 0; $i -lt $turns; $i++) {
    $messages += @{ role = 'user'; content = "$($facts[$i]) $($questions[$i])" }
    $body = @{ model = $model; messages = $messages; stream = $false; keep_alive = '10m'; options = @{ temperature = 0; num_predict = 24 } }
    $sw = [System.Diagnostics.Stopwatch]::StartNew()
    $resp = $null
    try {
        $resp = Invoke-Api 'POST' "$cpp/api/chat" $body
    } catch {
        Write-Host ("  ход {0}: ОШИБКА {1}" -f ($i + 1), $_.Exception.Message) -ForegroundColor Red
        $fail++
        break
    }
    $sw.Stop()
    $answer = $resp.message.content
    $messages += @{ role = 'assistant'; content = $answer }
    $perTurn += [pscustomobject]@{
        turn          = $i + 1
        ms            = [int]$sw.ElapsedMilliseconds
        prompt_tokens = [int]$resp.prompt_eval_count
        answer        = if ($answer.Length -gt 40) { $answer.Substring(0, 40) } else { $answer }
    }
    Write-Host ("  ход {0}: {1} мс, prompt={2}, ответ: {3}" -f ($i + 1), $sw.ElapsedMilliseconds, $resp.prompt_eval_count, $perTurn[-1].answer) -ForegroundColor DarkGray
}

$s1 = Get-PrefixState
$deltaSaves = $s1.saves - $s0.saves
$deltaRestores = $s1.restores - $s0.restores
$deltaHits = $s1.restore_hits - $s0.restore_hits
$deltaMisses = $s1.restore_misses - $s0.restore_misses
$deltaReused = $s1.reused_tokens - $s0.reused_tokens
$deltaErrors = ($s1.restore_errors - $s0.restore_errors) + ($s1.save_errors - $s0.save_errors)

Write-Host ""
Write-Host ("  prefix_state: saves={0} restores={1} hits={2} misses={3} reused_tokens={4} errors={5} bytes={6}" -f `
    $deltaSaves, $deltaRestores, $deltaHits, $deltaMisses, $deltaReused, $deltaErrors, $s1.bytes) -ForegroundColor Cyan

Check 'снимки состояния сохраняются (saves > 0)' ($deltaSaves -gt 0) "saves=$deltaSaves"
Check 'снимок восстанавливается (hits > 0)' ($deltaHits -gt 0) "hits=$deltaHits, restores=$deltaRestores"
Check 'восстановление без ошибок' ($deltaErrors -eq 0) "errors=$deltaErrors"
Check 'префикс переиспользован (reused_tokens > 0)' ($deltaReused -gt 0) "reused_tokens=$deltaReused"

# Ускорение: первый ход — полный prefill, дальше — восстановление префикса.
if ($perTurn.Count -ge 3) {
    $first = $perTurn[0].ms
    $later = ($perTurn | Select-Object -Skip 1 | Measure-Object -Property ms -Average).Average
    Write-Host ("  время ходов: первый {0} мс, среднее следующих {1} мс" -f $first, [int]$later) -ForegroundColor Cyan
    Check 'следующие ходы быстрее первого' ($later -lt $first) ("first=$first later=" + [int]$later)
} else {
    $fail++
    Write-Host '  FAIL недостаточно ходов для замера ускорения' -ForegroundColor Red
}

# Доля переиспользования: reused_tokens — суммарно по ходам, поэтому делим на
# СУММУ prompt-токенов ходов 2..N (у первого восстанавливать нечего).
if ($perTurn.Count -ge 2) {
    $sumLaterPrompts = ($perTurn | Select-Object -Skip 1 | Measure-Object -Property prompt_tokens -Sum).Sum
    if ($sumLaterPrompts -gt 0) {
        $share = [math]::Round(100.0 * $deltaReused / $sumLaterPrompts, 1)
        Write-Host ("  переиспользовано {0} токенов из {1} prompt-токенов ходов 2..N ({2}%)" -f $deltaReused, $sumLaterPrompts, $share) -ForegroundColor Cyan
        Check 'доля переиспользования > 10%' ($share -gt 10) "share=$share%"
    }
}

Write-Host ""
if ($fail -eq 0) { Write-Host "R862 prefix-state: OK ($ok checks)" -ForegroundColor Green; exit 0 }
Write-Host "R862 prefix-state: FAILED ($fail из $($ok + $fail))" -ForegroundColor Red
exit 1
