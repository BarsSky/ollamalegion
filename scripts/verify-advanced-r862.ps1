# verify-advanced-r862.ps1 — R862 (2026-12-07)
#
# Живая проверка расширенных параметров llama.cpp на локальном стенде:
#   1. загрузка с advanced (n_ubatch=256, load_mode=mmap, kv_unified=false);
#   2. /api/models отдаёт фактически применённые advanced (ModelInfo.Advanced);
#   3. reload без advanced наследует их (не сбрасывает на дефолты);
#   4. reload с advanced={} снимает их (возврат к дефолтам llama.cpp);
#   5. невалидное значение — отказ, а не молчаливый дефолт;
#   6. профиль на балансере: PUT с advanced → GET содержит его (мерж).
#
# Запуск: powershell -NoProfile -ExecutionPolicy Bypass -File .\verify-advanced-r862.ps1
# Требует: локальный стек ol-stack-* (cppworker :18092, балансер :18080).

$ErrorActionPreference = 'Stop'
$token = 'changeme-bundled-with-agent-token'
$cpp = 'http://localhost:18092'
$lb = 'http://localhost:18080'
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
        $params.Body = ($body | ConvertTo-Json -Depth 8)
    }
    return Invoke-RestMethod @params
}

function Get-ModelEntry() {
    $models = Invoke-Api 'GET' "$cpp/api/models" $null
    return $models.models | Where-Object { $_.name -eq $model } | Select-Object -First 1
}

# Ждём, пока воркер увидит файл модели (после рестарта сканирование идёт фоном).
function Wait-Inventory($timeoutSec = 60) {
    $deadline = (Get-Date).AddSeconds($timeoutSec)
    while ((Get-Date) -lt $deadline) {
        try {
            $models = Invoke-Api 'GET' "$cpp/api/models" $null
            if ($models.models | Where-Object { $_.name -eq $model }) { return $true }
        } catch { }
        Start-Sleep -Seconds 2
    }
    return $false
}

Write-Host "R862: расширенные параметры llama.cpp — живая проверка" -ForegroundColor Cyan

# /api/models перечисляет ТОЛЬКО загруженные модели, поэтому «видит файл» проверяем
# не здесь: загрузка ниже — и есть проверка доступности файла.
# Check 'воркер видит модель' (Wait-Inventory) "нет $model в /api/models"

# Чистое состояние: выгружаем, если загружено.
try { Invoke-Api 'POST' ("$cpp/api/models/unload?name=" + [uri]::EscapeDataString($model) + '&force=true') $null | Out-Null } catch { }

# 1. Загрузка с advanced.
$load = Invoke-Api 'POST' "$cpp/api/models/load?wait=true&waitTimeoutSec=600" @{
    name        = $model
    contextSize = 4096
    gpuLayers   = -1
    advanced    = @{ n_ubatch = 256; load_mode = 'mmap'; kv_unified = $false }
}
Check 'загрузка с advanced прошла' ($load.status -eq 'loaded' -or $load.status -eq 'already_loaded') ($load | ConvertTo-Json -Compress)

# 2. Фактически применённые значения видны наружу.
$m = Get-ModelEntry
Check 'ModelInfo.Advanced заполнен' ($m -and $m.advanced) "advanced пуст: $($m.advanced | ConvertTo-Json -Compress)"
if ($m -and $m.advanced) {
    Check 'n_ubatch фактический = 256' ($m.advanced.n_ubatch -eq 256) "n_ubatch=$($m.advanced.n_ubatch)"
    Check 'load_mode фактический = mmap' ($m.advanced.load_mode -eq 'mmap') "load_mode=$($m.advanced.load_mode)"
    Check 'kv_unified фактический = false' ($m.advanced.kv_unified -eq $false) "kv_unified=$($m.advanced.kv_unified)"
}

# 3. Reload БЕЗ advanced наследует настройки (иначе preflight-reload их сбросит).
$r = Invoke-Api 'POST' "$cpp/api/models/reload?wait=true&waitTimeoutSec=600" @{ name = $model; contextSize = 4096 }
$m = Get-ModelEntry
Check 'reload без advanced НЕ сбросил n_ubatch' ($m -and $m.advanced -and $m.advanced.n_ubatch -eq 256) "status=$($r.status), advanced=$($m.advanced | ConvertTo-Json -Compress)"

# 4. Reload с {} снимает настройки (сила: явное снятие).
$r = Invoke-Api 'POST' "$cpp/api/models/reload?wait=true&waitTimeoutSec=600" @{ name = $model; contextSize = 4096; advanced = @{}; force = $true }
$m = Get-ModelEntry
Check 'reload с {} снял advanced' ($m -and -not $m.advanced) "status=$($r.status), advanced=$($m.advanced | ConvertTo-Json -Compress)"

# 5. Невалидное значение — отказ, а не тихий дефолт.
$bad = $null
try {
    $r = Invoke-Api 'POST' "$cpp/api/models/reload?wait=true&waitTimeoutSec=120" @{ name = $model; advanced = @{ load_mode = 'bogus' }; force = $true }
    if ($r -and $r.status -eq 'error') { $bad = ($r | ConvertTo-Json -Compress) }
    elseif ($r -and $r.error) { $bad = $r.error }
} catch { $bad = $_.Exception.Message }
Check 'невалидный load_mode отвергнут' ($bad -ne $null) 'запрос с load_mode=bogus прошёл без ошибки'
if ($bad) { Write-Host "       ответ: $bad" -ForegroundColor DarkGray }

# 6. Профиль на балансере: advanced сохраняется (мерж) и виден в GET.
$esc = [uri]::EscapeDataString($model)
Invoke-Api 'PUT' "$lb/api/v1/cppworker/model-profiles/$esc" @{ contextLength = 4096; advanced = @{ n_ubatch = 256; load_mode = 'mmap' } } | Out-Null
$prof = Invoke-Api 'GET' "$lb/api/v1/cppworker/model-profiles/$esc" $null
Check 'профиль хранит advanced' ($prof.profile -and $prof.profile.advanced -and $prof.profile.advanced.n_ubatch -eq 256) ($prof.profile | ConvertTo-Json -Compress)

# Уборка: убираем тестовый профиль и выгружаем модель.
try { Invoke-Api 'DELETE' "$lb/api/v1/cppworker/model-profiles/$esc" $null | Out-Null } catch { }
try { Invoke-Api 'POST' ("$cpp/api/models/unload?name=" + [uri]::EscapeDataString($model) + '&force=true') $null | Out-Null } catch { }

Write-Host ""
if ($fail -eq 0) { Write-Host "R862 verify: OK ($ok checks)" -ForegroundColor Green; exit 0 }
Write-Host "R862 verify: FAILED ($fail из $($ok + $fail))" -ForegroundColor Red
exit 1
