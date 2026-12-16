#Requires -Version 5.1
# =============================================================================
# unimate-mock-e2e-smoke.ps1 - обёртка над unimate-mock-e2e-smoke.py.
# =============================================================================
# Сквозная проверка UniMate без Docker/GPU: балансер → unimateworker →
# Python-мок движка по http_json. Сама логика в .py (стандартная библиотека),
# обёртка нужна для привычного запуска из PowerShell и CI-скриптов.
#
#   powershell -ExecutionPolicy Bypass -File scripts\unimate-mock-e2e-smoke.ps1
#   powershell -ExecutionPolicy Bypass -File scripts\unimate-mock-e2e-smoke.ps1 -SkipBuild
# =============================================================================
[CmdletBinding()]
param(
    [switch]$SkipBuild,
    [string]$Python = ''
)
$ErrorActionPreference = 'Stop'
$root = Split-Path -Parent $PSScriptRoot
$scriptPath = Join-Path $PSScriptRoot 'unimate-mock-e2e-smoke.py'
if (-not (Test-Path $scriptPath)) { throw "не найден $scriptPath" }
$py = $Python
if ([string]::IsNullOrWhiteSpace($py)) {
    $cmd = Get-Command python -ErrorAction SilentlyContinue
    if ($cmd) { $py = $cmd.Source }
    else {
        $cmd = Get-Command py -ErrorAction SilentlyContinue
        if ($cmd) { $py = $cmd.Source }
    }
}
if (-not $py) { throw 'не найден Python (укажите -Python C:\path\python.exe)' }
$pyArgs = @($scriptPath)
if ($SkipBuild) { $pyArgs += '--skip-build' }
& $py @pyArgs
exit $LASTEXITCODE
