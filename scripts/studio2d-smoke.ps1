#Requires -Version 5.1
<#
.SYNOPSIS
  Smoke for studio2dworker: start binary, create a project, export all four
  engines and verify completed jobs with non-empty zip artifacts.

.DESCRIPTION
  No Docker or image backends are required. Runs the Go worker on a temporary
  port/data-dir, downloads each artifact and stops the process at the end.
  The temporary data directory is kept for diagnostics.

.EXAMPLE
  powershell -File scripts/studio2d-smoke.ps1
#>
param(
    [string]$WorkerExe = '',
    [int]$Port = 18220,
    [string]$DataDir = '',
    [string]$Token = $env:STUDIO2D_API_TOKEN
)

$ErrorActionPreference = 'Stop'
$repo = Split-Path -Parent $PSScriptRoot
if (-not $WorkerExe) { $WorkerExe = Join-Path $repo 'artifacts\studio2dworker.exe' }
if (-not $DataDir) {
    $DataDir = Join-Path $env:TEMP ('ollamalegion-studio2d-smoke-' + [guid]::NewGuid().ToString('N'))
}
$base = "http://127.0.0.1:$Port"
$headers = @{}
if ($Token) { $headers['X-API-Token'] = $Token }

if (-not (Test-Path $WorkerExe)) {
    Push-Location $repo
    try {
        & go build -tags llama_stub -o $WorkerExe ./cmd/studio2dworker
        if ($LASTEXITCODE -ne 0) { throw "go build studio2dworker failed (exit $LASTEXITCODE)" }
    } finally { Pop-Location }
}

$proc = $null
try {
    $proc = Start-Process -FilePath $WorkerExe -ArgumentList @('-port', "$Port", '-data-dir', $DataDir) -PassThru -WindowStyle Hidden
    $healthy = $false
    for ($i = 0; $i -lt 40; $i++) {
        try {
            $h = Invoke-WebRequest -Uri "$base/health" -UseBasicParsing -TimeoutSec 2
            if ($h.StatusCode -eq 200) { $healthy = $true; break }
        } catch { Start-Sleep -Milliseconds 250 }
    }
    if (-not $healthy) { throw "studio2dworker did not become healthy on $base" }

    $project = @{
        format = 'studio2d-project'; version = 1
        sheet = @{
            name = 'smoke'; dataUrl = 'data:image/png;base64,UE5H'; width = 16; height = 16
            cols = 1; rows = 1; fps = 8; animation = 'play'; mode = 'loop'
        }
        audio = $null; audio2 = $null
    } | ConvertTo-Json -Depth 8 -Compress
    $created = Invoke-RestMethod -Uri "$base/api/v1/studio2d/projects" -Method Post -ContentType 'application/json' -Body $project -Headers $headers
    $projectId = $created.project.id
    if (-not $projectId) { throw 'project create returned no id' }

    foreach ($engine in @('generic', 'godot', 'unity', 'flutter')) {
        $body = @{ projectId = $projectId; format = 'spritesheet'; engine = $engine } | ConvertTo-Json -Compress
        $job = Invoke-RestMethod -Uri "$base/api/v1/studio2d/jobs" -Method Post -ContentType 'application/json' -Body $body -Headers $headers
        $jobId = $job.id
        if (-not $jobId) { throw "job create returned no id for $engine" }
        $done = $null
        for ($i = 0; $i -lt 60; $i++) {
            $cur = Invoke-RestMethod -Uri "$base/api/v1/studio2d/jobs/$jobId" -Headers $headers
            if ($cur.state -eq 'completed' -or $cur.state -eq 'failed' -or $cur.state -eq 'canceled') {
                $done = $cur; break
            }
            Start-Sleep -Milliseconds 200
        }
        if (-not $done) { throw "job $jobId ($engine) timed out" }
        if ($done.state -ne 'completed') { throw "job $jobId ($engine) state=$($done.state): $($done.error)" }
        $artifact = @($done.artifacts)[0]
        if (-not $artifact -or -not $artifact.name) { throw "job $jobId ($engine) returned no artifact" }
        $out = Join-Path $DataDir ("export-" + $engine + ".zip")
        Invoke-WebRequest -Uri "$base/api/v1/studio2d/artifacts/$jobId/$($artifact.name)" -OutFile $out -UseBasicParsing -Headers $headers
        $size = (Get-Item $out).Length
        if ($size -le 0) { throw "artifact for $engine is empty" }
        Write-Host "OK engine=$engine job=$jobId artifact=$size bytes"
    }
    Write-Host "OK studio2d smoke project=$projectId data=$DataDir"
} finally {
    if ($proc -and -not $proc.HasExited) {
        Stop-Process -Id $proc.Id -Force
    }
}
