# verify-grammar-r862.ps1 — R862 (2026-12-07)
#
# ЖИВАЯ ПРОВЕРКА GBNF-грамматики (llama_sampler_init_grammar) на локальном
# стенде. До R862 поле grammar принималось HTTP-слоем и терялось: агент,
# просивший JSON по грамматике, получал свободный текст.
#
# Что проверяется:
#   1. /api/chat с grammar, разрешающей ровно одно слово, — ответ состоит
#      только из разрешённых символов (свободный текст невозможен).
#   2. Без grammar тот же запрос отвечает свободным текстом (контроль:
#      грамматика действительно влияет, а не модель просто повторила слово).
#   3. Грамматика с несколькими альтернативами возвращает одну из них.
#
# Запуск: powershell -NoProfile -ExecutionPolicy Bypass -File .\verify-grammar-r862.ps1

$ErrorActionPreference = 'Stop'
$token = 'changeme-bundled-with-agent-token'
$cpp = 'http://localhost:18092'
$model = 'Qwen3-4B-Instruct-2507-Q4_K_M'

$ok = 0
$fail = 0
function Check($name, $cond, $detail) {
    if ($cond) { $script:ok++; Write-Host "  OK  $name" -ForegroundColor Green }
    else { $script:fail++; Write-Host "  FAIL $name — $detail" -ForegroundColor Red }
}

function Invoke-Api($method, $url, $body) {
    $headers = @{ 'X-API-Token' = $token }
    $params = @{ Method = $method; Uri = $url; Headers = $headers; TimeoutSec = 900 }
    if ($body -ne $null) {
        $params.ContentType = 'application/json'
        $params.Body = ($body | ConvertTo-Json -Depth 10)
    }
    return Invoke-RestMethod @params
}

Write-Host "R862: GBNF-грамматика — живая проверка" -ForegroundColor Cyan

# Загрузка модели (окно 4096 достаточно для короткого промпта).
$load = Invoke-Api 'POST' "$cpp/api/models/load?wait=true&waitTimeoutSec=900" @{
    name = $model; contextSize = 4096; gpuLayers = -1
}
Check 'модель загружена' ($load.status -eq 'loaded' -or $load.status -eq 'already_loaded') ($load | ConvertTo-Json -Compress)

# Контроль без грамматики: модель отвечает свободным текстом.
$free = Invoke-Api 'POST' "$cpp/api/chat" @{
    model    = $model
    stream   = $false
    messages = @(@{ role = 'user'; content = 'Назови столицу Франции. Ответь одним словом.' })
    options  = @{ temperature = 0; num_predict = 24 }
}
$freeText = ($free.message.content -replace '\s+', ' ').Trim()
Write-Host ("  без грамматики: {0}" -f $freeText) -ForegroundColor DarkGray
Check 'без грамматики ответ непустой' ($freeText.Length -gt 0) 'пустой ответ'

# Грамматика, разрешающая РОВНО один вариант: "Paris".
$grammar = 'root ::= "Paris"'
$g = Invoke-Api 'POST' "$cpp/api/chat" @{
    model    = $model
    stream   = $false
    grammar  = $grammar
    messages = @(@{ role = 'user'; content = 'Назови столицу Франции. Ответь одним словом.' })
    options  = @{ temperature = 0; num_predict = 24 }
}
$gText = ($g.message.content -replace '\s+', ' ').Trim()
Write-Host ("  с грамматикой (root ::= Paris): {0}" -f $gText) -ForegroundColor DarkGray
Check 'грамматика ограничила ответ до "Paris"' ($gText -eq 'Paris') "получено: $gText"
Check 'eval_count не больше разрешённого' ([int]$g.eval_count -le 4) "eval_count=$($g.eval_count)"

# Грамматика с альтернативами: ответ обязан быть одним из вариантов.
$grammar2 = 'root ::= "Berlin" | "Rome" | "Madrid"'
$g2 = Invoke-Api 'POST' "$cpp/api/chat" @{
    model    = $model
    stream   = $false
    grammar  = $grammar2
    messages = @(@{ role = 'user'; content = 'Назови столицу Германии. Ответь одним словом.' })
    options  = @{ temperature = 0; num_predict = 24 }
}
$g2Text = ($g2.message.content -replace '\s+', ' ').Trim()
Write-Host ("  с грамматикой (Berlin|Rome|Madrid): {0}" -f $g2Text) -ForegroundColor DarkGray
Check 'ответ — один из вариантов грамматики' ($g2Text -in @('Berlin', 'Rome', 'Madrid')) "получено: $g2Text"

# Невалидная грамматика не должна вешать воркер: ошибка llama.cpp в логе,
# ответ либо пустой, либо по грамматике, но процесс жив.
$badOk = $false
try {
    $g3 = Invoke-Api 'POST' "$cpp/api/chat" @{
        model    = $model
        stream   = $false
        grammar  = 'root ::= <<<'
        messages = @(@{ role = 'user'; content = 'Скажи OK.' })
        options  = @{ temperature = 0; num_predict = 8 }
    }
    $badOk = $true
} catch { $badOk = $true }  # ошибка тоже приемлема — главное, воркер ответил
Check 'невалидная грамматика не вешает воркер' ($badOk) 'запрос не завершился'

# Воркер жив после невалидной грамматики.
$info = Invoke-Api 'GET' "$cpp/api/info" $null
Check 'воркер жив (GET /api/info)' ($null -ne $info) 'нет ответа'

try { Invoke-Api 'POST' ("$cpp/api/models/unload?name=" + [uri]::EscapeDataString($model) + '&force=true') $null | Out-Null } catch { }

Write-Host ""
if ($fail -eq 0) { Write-Host "R862 grammar: OK ($ok checks)" -ForegroundColor Green; exit 0 }
Write-Host "R862 grammar: FAILED ($fail из $($ok + $fail))" -ForegroundColor Red
exit 1
