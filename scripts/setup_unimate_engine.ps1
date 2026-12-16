# setup_unimate_engine.ps1 - скачать веса UniMate в том hfpull для unimate-engine.
#
# ЗАЧЕМ. Образ unimate-engine не содержит чекпойнтов (CC BY-NC 4.0, 0.77-1.19 ГБ
# на модель). Скрипт запускает install_weights.py ВНУТРИ уже собранного образа
# unimate-engine (том ol-unimate-weights) и пишет hf-manifest.json, по которому
# unimateworker проверяет готовность весов.
#
# Требуется: собранный образ unimate-engine и Docker с доступом к huggingface.co.
#   docker build -t ollama-legion/unimate-engine:dev -f docker/unimate-engine/Dockerfile .
#   pwsh -File scripts/setup_unimate_engine.ps1 -Models unimate_uniml3d_f60_v3
#   pwsh -File scripts/setup_unimate_engine.ps1 -Models unimate_uniml3d_f60_v3,unimate_mixamo_f60_v2
#
# ВАЖНО: после установки включите движок в unimateworker:
#   UNIMATE_ENGINE_ENABLED=true, UNIMATE_MOCK_ENABLED=false (deployments/.env.unimate).
[CmdletBinding()]
param(
    [string]$Image = "ollama-legion/unimate-engine:dev",
    [string]$Volume = "ol-unimate-weights",
    [string[]]$Models = @("unimate_uniml3d_f60_v3"),
    [string]$Token = ""
)
$ErrorActionPreference = "Stop"
$root = Split-Path -Parent $PSScriptRoot
$bridge = Join-Path $root "tools\unimate-bridge"
if (-not (Test-Path $bridge)) { throw "не найден $bridge" }

$dockerArgs = @("run", "--rm", "-v", "${Volume}:/weights", "-v", "${bridge}:/bridge:ro")
if ($Token) { $dockerArgs += @("-e", "HF_TOKEN=$Token") }
$dockerArgs += @($Image, "python3", "/bridge/install_weights.py", "--root", "/weights", "--models")
$dockerArgs += $Models
Write-Host ("docker " + ($dockerArgs -join " "))
& docker @dockerArgs
if ($LASTEXITCODE -ne 0) { throw "install_weights.py завершился с кодом $LASTEXITCODE" }
Write-Host "Готово. Проверьте веса: docker run --rm -v ${Volume}:/weights alpine ls /weights/Linzhan/UniMate/main"
