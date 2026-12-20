# scripts/clean-host-build.ps1 — R809 (2026-11-30): поднять стенд на ЧИСТОМ хосте.
#
# ЗАЧЕМ. Локальные образы ollama-legion/* нигде не публикуются: `up -d` на чистом
# хосте пытается их СКАЧАТЬ и падает `authorization failed`. Кроме того, сборка
# cppworker требует build-arg LLAMA_BUILD из сабмодуля c/llama.cpp, иначе
# Dockerfile валит `FATAL: LLAMA_BUILD not supplied`. Скрипт делает обязательный
# порядок сам: identity → сборка всех образов профиля all → up -d.
#
# ПОЧЕМУ НЕ ТОЛЬКО BUILD. В compose есть сервисы без build (agent/ollama-agent) и
# сервисы с тяжёлыми целями; профиль all покрывает ровно стенд: balancer, webui,
# cppworker-gpu, imageworker, mediaworker, trainer, gguf-reexport.

[CmdletBinding()]
param(
    # Только поднять уже собранные образы (без сборки).
    [switch]$SkipBuild,
    # Только собрать, не поднимать.
    [switch]$NoUp,
    # Остановить стенд профиля all (тома сохраняются).
    [switch]$Down,
    # Собрать заново без кэша (долго; для проверки Dockerfile на чистоте).
    [switch]$NoCache,
    [string]$RepoRoot = ''
)

$ErrorActionPreference = 'Stop'

if (-not $RepoRoot) { $RepoRoot = Split-Path -Parent $PSScriptRoot }
$deployments = Join-Path $RepoRoot 'deployments'
$compose = Join-Path $deployments 'docker-compose.stack.yml'

function Step([string]$m) { Write-Host "== $m" -ForegroundColor Cyan }
function Ok([string]$m) { Write-Host "   OK: $m" -ForegroundColor Green }
function Die([string]$m) { Write-Host "   ОШИБКА: $m" -ForegroundColor Red; exit 1 }

# --- 1. Предпосылки -------------------------------------------------------
Step '1. Предпосылки'
if (-not (Get-Command docker -ErrorAction SilentlyContinue)) { Die 'не найден docker' }
docker compose version *> $null
if ($LASTEXITCODE -ne 0) { Die 'не найден docker compose v2' }
Ok 'docker + compose'

if (-not (Get-Command nvidia-smi -ErrorAction SilentlyContinue)) {
    Write-Host '   ВНИМАНИЕ: nvidia-smi не найден — GPU-образы соберутся, но не запустятся с GPU' -ForegroundColor Yellow
} else {
    Ok 'nvidia-smi'
}

$llamaDir = Join-Path $RepoRoot 'c/llama.cpp'
if (-not (Test-Path (Join-Path $llamaDir 'ggml/include/ggml-rpc.h'))) {
    Die "сабмодуль c/llama.cpp не инициализирован: git submodule update --init --recursive"
}
Ok 'сабмодуль c/llama.cpp'

$envFile = Join-Path $deployments '.env'
if (-not (Test-Path $envFile)) {
    Copy-Item (Join-Path $deployments '.env.example') $envFile
    Write-Host '   создан deployments/.env из .env.example — ПРОВЕРЬТЕ токен и пароль' -ForegroundColor Yellow
}
Ok 'deployments/.env'

# --- 2. Identity (иначе сборка cppworker падает по страже) -----------------
Step '2. Identity сборки'
. (Join-Path $RepoRoot 'scripts/build-identity.ps1')

function Build-Service([string]$service, [string]$buildService) {
    $id = Get-BuildIdentity -Service $buildService -Version '0.7.569' -ImageTag 'dev'
    $env:GIT_COMMIT = $id.GitCommit
    $env:GIT_COMMIT_FULL = $id.GitCommitFull
    $env:GIT_COMMIT_DATE = $id.GitCommitDate
    $env:BUILD_DATE = $id.BuildDate
    $env:BUILD_AUTHOR = $id.Author
    if ($id.LlamaBuild) {
        $env:LLAMA_BUILD = $id.LlamaBuild
        $env:LLAMA_BUILD_DATE = $id.LlamaBuildDate
        $env:RPC_PROTO = $id.RpcProto
    }
    Write-Host ("   {0}: git={1} llama={2}" -f $service, $id.GitCommit, $id.LlamaBuild)
    $args = @('compose', '-f', $compose, '--profile', 'all', 'build')
    if ($NoCache) { $args += '--no-cache' }
    $args += $service
    Push-Location $deployments
    try { & docker @args } finally { Pop-Location }
    if ($LASTEXITCODE -ne 0) { Die "сборка $service не удалась (exit $LASTEXITCODE)" }
}

if ($Down) {
    Step 'Стоп стенда (профиль all)'
    Push-Location $deployments
    try { docker compose -f $compose --profile all down } finally { Pop-Location }
    Write-Host '   стенд остановлен, тома сохранены'
    exit 0
}

if (-not $SkipBuild) {
    Step '3. Сборка образов (профиль all)'
    # Порядок: сначала лёгкие, потом тяжёлые — так ошибка в Go-сервисе
    # выясняется за минуту, а не после получаса CUDA-сборки.
    Build-Service 'loadbalancer' 'balancer'
    Build-Service 'webui' 'webui'
    Build-Service 'mediaworker' 'mediaworker'
    Build-Service 'studio2dworker' 'studio2dworker'
    Build-Service 'gguf-reexport' 'gguf-reexport'
    Build-Service 'imageworker' 'imageworker'
    Build-Service 'cppworker-gpu' 'cppworker'
    Build-Service 'trainer' 'trainer'
    Ok 'все образы профиля all собраны'
}

if ($NoUp) {
    Step '4. Запуск пропущен (-NoUp)'
    exit 0
}

# --- 4. Запуск ------------------------------------------------------------
Step '4. Запуск стенда (профиль all)'
Push-Location $deployments
try {
    docker compose -f $compose --profile all up -d
} finally { Pop-Location }
if ($LASTEXITCODE -ne 0) { Die 'up -d не удался' }

Step '5. Проверка'
Start-Sleep -Seconds 10
$running = docker ps --format '{{.Names}}'
Write-Host ("   контейнеры: " + (($running | Where-Object { $_ -match '^ol-stack-' }) -join ', '))
$token = ((Get-Content $envFile | Where-Object { $_ -match '^CPPWORKER_API_TOKEN=' }) -split '=', 2)[1]
try {
    $health = Invoke-RestMethod -Uri 'http://127.0.0.1:18081/api/v1/health' -TimeoutSec 10
    Ok ('балансер жив: ' + ($health | ConvertTo-Json -Compress))
} catch {
    Write-Host "   ВНИМАНИЕ: /api/v1/health не ответил: $($_.Exception.Message)" -ForegroundColor Yellow
}
Write-Host '   WebUI: http://127.0.0.1:18083 — вход парой LB_ADMIN_USER/LB_ADMIN_PASSWORD из deployments/.env'
