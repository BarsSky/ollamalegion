<#
.SYNOPSIS
  R83 (2026-09-25): единый выпуск образов продового стека (bundled-with-agent).

.DESCRIPTION
  ЗАЧЕМ ЭТОТ СКРИПТ.

  До R83 выпуск состоял из отдельных скриптов (rebuild_balancer_r66a.ps1,
  rebuild_cppworker_r66a.ps1, rebuild_webui_r66d.ps1, deploy-agent-docker.ps1),
  и каждый обновлял версию ОПТУДЬ по-своему:

    - balancer  — переписывал строку `image:` в compose регуляркой;
    - cppworker — писал CPPWORKER_GPU_TAG в .env и .env.bundled-with-agent;
    - webui     — тоже переписывал `image:` в compose;
    - agent     — собирался через `docker compose --build` (тег `latest`).

  Три разных способа означали, что «выпустить всё согласованно» было нечем:
  пересобрали один компонент — три остальных остались на прежних версиях. Это
  ровно тот класс рассинхрона, который ловился в WebUI (?v=R66d рядом с ?v=R77
  в одной странице).

  ТЕПЕРЬ (путь 1+2+3 из плана):
    1. теги всех четырёх образов вынесены в переменные и читаются из
       deployments/.env (`${VAR:-default}` в compose) — compose при выпуске
       НЕ правится;
    2. каждая сборка дополнительно получает «последний» тег-алиас: у balancer/
       agent/webui — `latest` (у них нет взаимоисключающих вариантов), у
       cppworker — `latest-gpu-<arch>`, потому что cpu/stub/gpu-* делят один
       репозиторий и plain `latest` перезаписывался бы последней сборкой;
    3. ЭТОТ скрипт собирает все четыре, пишет теги ОДНИМ заходом и фиксирует
       манифест (тег + image id) — так «что раскатано» перестаёт быть знанием
       одного человека.

.PARAMETER Tag
  Тег выпуска. По умолчанию — r<ГГММДД-ЧЧММ>. Пустой тег не допускается:
  выпуск без версии невозможно ни откатить, ни отличить от предыдущего.

.PARAMETER Services
  Подмножество компонентов: balancer, cppworker, agent, webui, imageworker и
  опциональные модули mediaworker, trainer, gguf-reexport, studio2dworker (по
  умолчанию — первые пять). Опциональные модули выпускаются явно и
  раскатываются своим профилем compose (media / train / reexport / studio2d) —
  профиль подмешивается к -ComposeProfile автоматически.

.PARAMETER CudaArch
  CUDA_ARCH для cppworker (по умолчанию 86 = A10/RTX 30xx). Для H100/A100 менять.

.PARAMETER SkipBuild
  Только зафиксировать теги/манифест и пересоздать сервисы (без docker build).

.PARAMETER NoDeploy
  Не делать `docker compose up` — только собрать, протегировать и записать теги.

.PARAMETER NoAlias
  Не вешать «последний» тег-алиас.

.PARAMETER ComposeFile
  Какой compose-файл использовать для раскатки (по умолчанию — рабочий стенд:
  docker-compose.stack.yml). Именно он управляет ТЕКУЩИМ стендом (`ol-stack-*`);
  docker-compose.cppworker-bundled-with-agent.yml — отдельный проект
  (`ol-bundled-*`), который делит те же порты и падает с
  «Bind for 0.0.0.0:18080 failed: port is already allocated».

.PARAMETER ComposeProfile
  Профиль compose для раскатки (по умолчанию full: loadbalancer + webui +
  cppworker-gpu + agent).

.EXAMPLE
  pwsh -File scripts/release-all.ps1 -Tag r83-submodule-v1
  pwsh -File scripts/release-all.ps1 -Tag r83 -Services webui,balancer
  pwsh -File scripts/release-all.ps1 -Tag r83 -SkipBuild -NoDeploy   # только перепин
#>
param(
    [string]$Tag = "",
    [string[]]$Services = @("balancer", "cppworker", "agent", "webui", "imageworker"),
    # R493-арх (2026-11-12): СПИСОК архитектур, а не одно число.
    #
    # ЖИВОЙ ФАКТ. Здесь стояло `[int]$CudaArch = 86`, и любой выпуск собирал
    # cppworker ТОЛЬКО под sm_86 — независимо от `CUDA_ARCH` в deployments/.env
    # (там было записано 75;86;120). Оператор видел в .env одно, а в образе —
    # `CPPWORKER_CUDA_ARCH_BUILT=86`, то есть на карте 7.5 или 12.0 образ падал бы
    # с «no kernel image is available for execution on the device» (этот класс уже
    # ловил гард R135, но здесь причина была не в карте, а в сборке).
    # Кроме того `[int]` физически не принимает список через ";" — значения вида
    # 75;86;120 отбрасывались/падали приведением типа.
    #
    # Правило теперь: параметр → переменная CUDA_ARCH из deployments/.env → "86".
    [string]$CudaArch = "",
    # Версия базового образа CUDA (ARG CUDA_VERSION в Dockerfile.gpu).
    # Пусто → берётся CUDA_VERSION из deployments/.env, иначе дефолт Dockerfile.
    # Нужна именно затем, чтобы можно было назвать архитектуру 120 (Blackwell):
    # CUDA 12.2 её не знает и падает на «Unsupported gpu architecture
    # 'compute_120'» — для 120 нужна 12.8+.
    [string]$CudaVersion = "",
    # Реестр базового образа CUDA для cppworker (ARG CUDA_BASE в Dockerfile.gpu).
    # Оставлено настраиваемым намеренно: зеркало по умолчанию (timeweb) отдаёт
    # слой devel-образа 2.34 GB со скоростью ~110 KB/s, и сборка висит часами.
    # Быстрый обход: -CudaBase mirror.gcr.io/nvidia/cuda (проверено: 77 MB/s).
    [string]$CudaBase = "",
    [switch]$SkipBuild,
    [switch]$NoDeploy,
    [switch]$NoAlias,
    # R83-политика (2026-10-01): раскатка — ОДНИМ рабочим способом, тем же
    # compose, которым живёт стенд. Раньше по умолчанию брался
    # docker-compose.cppworker-bundled-with-agent.yml (проект ol-bundled-*),
    # который делит порты с рабочим стендом ol-stack-* и падал на 18080.
    [string]$ComposeFile = "docker-compose.stack.yml",
    [string]$ComposeProfile = "full,worker",
    # R486: прогон «на сухую» — печатает, ЧТО было бы собрано и с какими
    # build-arg'ами идентичности, но не вызывает docker и не трогает теги
    # в deployments/.env и release-manifest.json. Нужен, чтобы проверять проводку
    # идентичности без 20-минутной сборки и без правки живого стенда.
    [switch]$DryRun
)

$ErrorActionPreference = "Continue"

# R486: в DryRun команды не выполняются, а печатаются. Отдельная функция, потому
# что `echo` — cmdlet, а не программа: `& 'echo' build -t x` он разбирает как свои
# параметры и падает («parameter cannot be found»).
function Invoke-DockerDryRun {
    param([Parameter(ValueFromRemainingArguments = $true)]$Rest)
    Write-Host ("DRY: docker " + ($Rest -join ' ')) -ForegroundColor Yellow
    $global:LASTEXITCODE = 0
}
$dockerBin = if ($DryRun) { 'Invoke-DockerDryRun' } else { 'docker' }
$repoRoot = Split-Path -Parent $PSScriptRoot
Set-Location $repoRoot

# Общие операции с тегами — тот же код, что используют rebuild_*.ps1
# (единая реализация вместо трёх разных способов).
. (Join-Path $PSScriptRoot 'lib-image-tags.ps1')

# R83 (2026-09-28): локальный репозиторий образов — та же переменная, что читает
# compose (deployments/.env → IMAGE_REGISTRY). Пусто = стандартный путь.
. (Join-Path $PSScriptRoot 'lib-image-registry.ps1')

# R486: единственный вычислитель идентичности сборки (git + сабмодуль
# c/llama.cpp + RPC_PROTO из ggml-rpc.h). Значения передаются build-arg'ами
# и печётся в образ; руками в .env их больше не задают.
. (Join-Path $PSScriptRoot 'build-identity.ps1')
# R493/долг 15b: ЕДИНСТВЕННЫЙ писатель манифеста. Раньше манифест собирался здесь
# из {service, variable, image, imageTag, imageId, alias} и на каждом выпуске
# терял per-image идентичность (commit/buildDate/author, у cppworker llama+rpc) и
# блок standDeployed с доказательствами приёмки — наблюдалось дважды 2026-11-11.
# Теперь идентичность берётся из OCI-меток самого образа, а неполный манифест не
# пишется вовсе (throw до записи).
. (Join-Path $PSScriptRoot 'lib-release-manifest.ps1')
# R867-fix (2026-12-09): ВОЗВРАЩАЕМ Continue ПОСЛЕ DOT-SOURCING.
#
# build-identity.ps1 и lib-release-manifest.ps1 выставляют в своей области видимости
# $ErrorActionPreference='Stop'. При dot-sourcing это ОБЩАЯ область: до этой строки
# скрипт жил с Stop, и первая же строка прогресса `docker build` (Docker пишет её в
# stderr) превращалась в NativeCommandError и обрывала выпуск ПОСЛЕ сборки первого
# образа. Живой отказ 2026-12-09: balancer собран, cppworker/webui/agent даже не
# начинали собираться, exit=1 без внятного сообщения. В интерактивной консоли
# stderr не маршрутизируется через PowerShell, поэтому дефект не воспроизводился —
# он проявляется при перенаправлении вывода (CI, логи выпуска).
$ErrorActionPreference = "Continue"
$registryPrefix = Get-ImageRegistryPrefix -EnvDir (Join-Path $PSScriptRoot '..\deployments')

if ([string]::IsNullOrWhiteSpace($Tag)) {
    $Tag = "r" + (Get-Date -Format 'yyMMdd-HHmm')
}
if ($Tag -notmatch '^[A-Za-z0-9._-]+$') {
    throw "Недопустимый тег '$Tag': разрешены только буквы, цифры, точка, подчёркивание и дефис"
}

# R83-политика (2026-10-01): файл compose и профиль приходят из параметров.
# По умолчанию — рабочий стенд (docker-compose.stack.yml --profile full), потому
# что «единый рабочий метод» = тот же compose, которым стенд живёт.
$envDir = Join-Path $repoRoot "deployments"
$composePath = Join-Path $envDir $ComposeFile
$envPath = Join-Path $envDir ".env"
$envContainerPath = Join-Path $envDir ".env.bundled-with-agent"
$manifestPath = Join-Path $envDir "release-manifest.json"

# --- архитектуры CUDA: параметр → deployments/.env → дефолт -------------------
# Читаем .env, а не только окружение процесса: оператор задаёт CUDA_ARCH там, и
# образ обязан совпасть с заявленным намерением (иначе .env говорит «75;86;120»,
# а в образе 86 — ровно та расхождение «намерение vs факт», что чинил R486 для
# идентичности сборки).
function Get-EnvValueR493 {
    param([string]$Path, [string]$Name)
    if (-not (Test-Path $Path)) { return "" }
    $line = Get-Content $Path | Where-Object { $_ -match "^$Name=" } | Select-Object -Last 1
    if (-not $line) { return "" }
    return ($line -replace "^$Name=", "").Trim()
}

if ([string]::IsNullOrWhiteSpace($CudaArch)) {
    $CudaArch = Get-EnvValueR493 -Path $envPath -Name "CUDA_ARCH"
}
if ([string]::IsNullOrWhiteSpace($CudaArch)) { $CudaArch = "86" }
$CudaArch = ($CudaArch -replace '\s', '')
if ($CudaArch -notmatch '^[A-Za-z0-9_;.,-]+$') {
    throw "Недопустимый CUDA_ARCH '$CudaArch': ожидается список вида '86' или '75;86;120'"
}

if ([string]::IsNullOrWhiteSpace($CudaVersion)) {
    $CudaVersion = Get-EnvValueR493 -Path $envPath -Name "CUDA_VERSION"
}

# Реестр базового образа CUDA: тоже из deployments/.env, если не задан параметром.
# Оператор пишет его там осознанно (медленное зеркало тянет 2.3 ГБ часами), и
# сборка «мимо .env» — это опять расхождение намерения и факта.
if ([string]::IsNullOrWhiteSpace($CudaBase)) {
    $CudaBase = Get-EnvValueR493 -Path $envPath -Name "CUDA_BASE"
}

# Список архитектур без префикса sm_ — как в build-arg и в гарде R135.
$archList = @($CudaArch -split '[;,]' | ForEach-Object { ($_ -replace '^sm_', '').Trim() } | Where-Object { $_ })
$needsBlackwell = ($archList | Where-Object { [int]$_ -ge 100 }).Count -gt 0
# Версия, которую реально возьмёт Dockerfile, если не передать CUDA_VERSION.
$effectiveCudaVersion = if ($CudaVersion -ne "") { $CudaVersion } else { "12.2.0" }
$cudaMajorMinor = $effectiveCudaVersion -replace '^(\d+\.\d+).*$', '$1'
if ($needsBlackwell -and ([double]$cudaMajorMinor -lt 12.8)) {
    throw ("CUDA_ARCH='$CudaArch' содержит архитектуру 100+ (Blackwell/sm_120), " +
        "а базовый образ CUDA $effectiveCudaVersion её не знает: компилятор упадёт на " +
        "«Unsupported gpu architecture 'compute_120'» уже после долгой сборки. " +
        "Передайте -CudaVersion 12.8.0 (или CUDA_VERSION=12.8.0 в deployments/.env) " +
        "и повторите выпуск.")
}
$cudaArchTag = ($archList -join '-')  # для docker-тега: точка с запятой в теге недопустима
Write-Host ("архитектуры CUDA: {0} (тег-алиас latest-gpu-{1}, базовый образ CUDA {2})" -f
    ($archList -join ';'), $cudaArchTag, $effectiveCudaVersion) -ForegroundColor Cyan

# Компонент → (переменная в deployments/.env, image repo, полный тег для образа)
# ВНИМАНИЕ: для cppworker compose добавляет префикс `gpu-`, поэтому переменная
# хранит тег БЕЗ него (совпадает с прежним поведением rebuild_cppworker_*.ps1).
$spec = @{
    balancer  = @{ Var = "BALANCER_TAG";        Repo = "ollama-legion/balancer";  ImageTag = $Tag;                 Alias = "latest" }
    cppworker = @{ Var = "CPPWORKER_GPU_TAG";   Repo = "ollama-legion/cppworker"; ImageTag = "gpu-$Tag";           Alias = "latest-gpu-$cudaArchTag" }
    agent     = @{ Var = "AGENT_TAG";           Repo = "ollama-legion/agent";     ImageTag = $Tag;                 Alias = "latest" }
    webui     = @{ Var = "WEBUI_TAG";           Repo = "ollama-legion/webui";     ImageTag = $Tag;                 Alias = "latest" }
    # R-Image Phase 9 (2026-10-03): imageworker в выпуске. Тег вариантный
    # (`latest-cuda`), потому что CUDA/Vulkan-сборки делят один репозиторий —
    # тот же принцип, что у cppworker (`latest-gpu-<arch>`).
    imageworker = @{ Var = "IMAGE_WORKER_TAG";  Repo = "ollama-legion/imageworker"; ImageTag = $Tag;               Alias = "latest-cuda" }
    # R709 (2026-11-23): gguf-reexport — опциональный модуль (compose-профиль
    # `reexport`). Тег у него СВОЙ, а не «как у балancer»: модуль не входит в
    # обычный выпуск стенда, его версия едет отдельно и записывается отдельной
    # строкой в .env/манифест.
    #
    # Optional=true означает: в СПИСОК ПО УМОЛЧАНИЮ он не входит и переменную
    # GGUF_REEXPORT_TAG не требуют ни проверка ниже, ни стенд. Выпускается явно:
    #   pwsh -File scripts/release-all.ps1 -Tag <тег> -Services gguf-reexport
    'gguf-reexport' = @{ Var = "GGUF_REEXPORT_TAG"; Repo = "ollama-legion/gguf-reexport"; ImageTag = $Tag;       Alias = "latest"; Optional = $true }
    # R-Media (2026-11-25): mediaworker — опциональный модуль (compose-профиль
    # `media`). Тот же принцип, что у gguf-reexport: свой тег, в обычный выпуск
    # стенда не входит, выпускается явно:
    #   pwsh -File scripts/release-all.ps1 -Tag <тег> -Services mediaworker
    'mediaworker' = @{ Var = "MEDIA_WORKER_TAG"; Repo = "ollama-legion/mediaworker"; ImageTag = $Tag; Alias = "latest"; Optional = $true }
    # R853 (2026-12-04): trainer — опциональный модуль (compose-профиль `train`).
    # Функционально это ЧЕТВЁРТЫЙ образ с Python-нагрузкой (torch), поэтому он
    # собирается ЦЕЛЬЮ compose (target torch), как imageworker, а не одной
    # docker build-командой: вариант сборки задаёт Dockerfile. Тег свой: модуль
    # не входит в обычный выпуск стенда и раскатывается профилем train.
    #   pwsh -File scripts/release-all.ps1 -Tag <тег> -Services trainer
    'trainer' = @{ Var = "TRAINER_TAG"; Repo = "ollama-legion/trainer"; ImageTag = $Tag; Alias = "latest"; Optional = $true }
    # R1017 (2026-12-20): studio2dworker — опциональный модуль (профиль `studio2d`).
    # Go-сервис проектов/экспорта 2D-студии; выпускается явно:
    #   pwsh -File scripts/release-all.ps1 -Tag <тег> -Services studio2dworker
    'studio2dworker' = @{ Var = "STUDIO2D_WORKER_TAG"; Repo = "ollama-legion/studio2dworker"; ImageTag = $Tag; Alias = "latest"; Optional = $true }
}
foreach ($svc in $Services) {
    if (-not $spec.ContainsKey($svc)) {
        throw "Неизвестный компонент '$svc'. Доступны: $($spec.Keys -join ', ')"
    }
}

Write-Host ""
Write-Host "======================================================================" -ForegroundColor Cyan
Write-Host "  R83 release: тег '$Tag', компоненты: $($Services -join ', ')" -ForegroundColor Cyan
Write-Host "======================================================================" -ForegroundColor Cyan
Write-Host ""

# Проверяем, что все нужные переменные вообще есть в .env: скрипты пишут тег
# заменой строки `VAR=...`, поэтому отсутствие строки = молчаливый no-op
# (переменная не выставится, compose возьмёт default — и выпуск «не доедет»).
#
# R709: опциональные компоненты (gguf-reexport) проверяются ТОЛЬКО когда их
# действительно собирают (-Services gguf-reexport). Иначе выпуск обычного стенда
# требовал бы строку тега модуля, которого на этом стенде нет, — ровно та
# «обязательная зависимость», которой у профиля reexport быть не должно.
$envLines = Get-Content $envPath
foreach ($svc in $spec.Keys) {
    if ($spec[$svc].Optional -and -not ($Services -contains $svc)) { continue }
    $varName = $spec[$svc].Var
    if (-not ($envLines | Where-Object { $_ -match "^$varName=" })) {
        if ($spec[$svc].Optional) {
            # R709: у ОПЦИОНАЛЬНОГО компонента строки в локальном .env может не
            # быть вовсе — переменная появилась в контракте позже, чем скопирован
            # .env. Дописываем сами (это и есть «выпуск пишет тег»), иначе
            # Set-ImageTagVar молча ничего не заменит и тег «не доедет».
            #
            # В DryRun НЕ пишем: сухой прогон обязан не менять deployments/.env
            # (иначе проверка проводки правит живой конфиг).
            if ($DryRun) {
                Write-Host ("DRY: в .env нет {0} — при выпуске строка была бы добавлена ({0}={1})" -f $varName, $spec[$svc].ImageTag) -ForegroundColor Yellow
            } else {
                Add-Content -Path $envPath -Value ("{0}={1}" -f $varName, $spec[$svc].ImageTag)
                $envLines = Get-Content $envPath
                Write-Host ("[{0}] в deployments/.env не было {1} — строка добавлена: {1}={2}" -f $svc, $varName, $spec[$svc].ImageTag) -ForegroundColor Yellow
            }
        } else {
            throw "В deployments/.env нет строки '$varName='. Добавьте её (см. комментарий R83 в .env) — иначе тег не запишется."
        }
    }
}

$results = @()

foreach ($svc in $Services) {
    $s = $spec[$svc]
    # R83: имя образа собирается с префиксом репозитория из IMAGE_REGISTRY —
    # ровно так же, как его ищет compose. Иначе `up -d` ушёл бы в registry за
    # образом, который только что собран локально под другим именем.
    $imageRef = Resolve-ImageRef -Prefix $registryPrefix -Name $s.Repo -Tag $s.ImageTag

    # R855 (2026-12-04): `-SkipBuild` = «зафиксировать то, что уже раскатано», а
    # не «переписать манифест новым тегом, которого нет в демоне».
    #
    # ЖИВОЙ РАССИНХРОН выпуска r261204-r855: cppworker не пересобирался, но
    # `.env` уже нёс gpu-r261203-2230; манифест переносил старую запись
    # gpu-r261127-r801, и check-image-tags.ps1 честно падал: «compose возьмёт
    # один образ, манифест фиксирует другой». Если образа под НОВЫМ тегом нет,
    # а текущий тег из .env указывает на существующий образ — фиксируем текущий.
    if ($SkipBuild -and -not (Get-ImageID -ImageRef $imageRef)) {
        $currentTag = Get-EnvValueR493 -Path $envPath -Name $s.Var
        if ($currentTag) {
            # cppworker: compose добавляет префикс `gpu-` к CPPWORKER_GPU_TAG, и
            # .env хранит тег БЕЗ него — иначе искали бы несуществующий
            # ollama-legion/cppworker:gpu-r261203-2230 вместо :r261203-2230.
            $candidates = @($currentTag)
            if ($s.ImageTag -match '^gpu-' -and $currentTag -notmatch '^gpu-') {
                $candidates += "gpu-$currentTag"
            }
            foreach ($candidateTag in $candidates) {
                $currentRef = Resolve-ImageRef -Prefix $registryPrefix -Name $s.Repo -Tag $candidateTag
                if (Get-ImageID -ImageRef $currentRef) {
                    Write-Host ("[{0}] -SkipBuild: образа {1} нет — фиксирую текущий {2}" -f $svc, $imageRef, $currentRef) -ForegroundColor Yellow
                    $imageRef = $currentRef
                    $s.ImageTag = $candidateTag
                    break
                }
            }
        }
    }

    # Образа нет ни под новым, ни под текущим тегом (например, agent вычищен
    # prune'ом, а запись о нём живёт в прошлом манифесте). В режиме -SkipBuild
    # это НЕ ошибка: сервис не пересобирался, его запись перенесётся из прошлого
    # манифеста как есть. Раньше здесь получалась запись с пустым imageId и
    # манифест не писался вовсе (живой отказ r261204-r855: agent/r261126-r791).
    if ($SkipBuild -and -not (Get-ImageID -ImageRef $imageRef)) {
        Write-Host ("[{0}] -SkipBuild: образа {1} нет в демоне — запись остаётся из прошлого манифеста" -f $svc, $imageRef) -ForegroundColor Yellow
        continue
    }

    # R486: идентичность считается ДО сборки и передаётся build-arg'ами.
    # Падение здесь — это отказ выпуска (не «собралось со штампом unknown»).
    $identity = Get-BuildIdentity -Service $svc -Version $Tag -ImageTag $s.ImageTag
    $idArgs = Get-BuildArgLinesR486 -Identity $identity
    # compose-сборка (imageworker) берёт build-arg'и из ОКРУЖЕНИЯ процесса —
    # env_file на них не действует.
    $env:GIT_COMMIT = $identity.GitCommit
    $env:GIT_COMMIT_FULL = $identity.GitCommitFull
    $env:GIT_COMMIT_DATE = $identity.GitCommitDate
    $env:BUILD_DATE = $identity.BuildDate
    $env:BUILD_AUTHOR = $identity.Author
    $env:VERSION = $identity.Version
    $env:IMAGE_TAG = $identity.ImageTag
    if ($identity.LlamaBuild) {
        $env:LLAMA_BUILD = $identity.LlamaBuild
        $env:LLAMA_BUILD_DATE = $identity.LlamaBuildDate
        $env:RPC_PROTO = $identity.RpcProto
    }

    if (-not $SkipBuild) {
        Write-Host "[$svc] build $imageRef (commit $($identity.GitCommit)) ..." -ForegroundColor Cyan
        switch ($svc) {
            "balancer" {
                & $dockerBin build @idArgs -t $imageRef -f docker/balancer/Dockerfile .
            }
            "cppworker" {
                # R493-арх: CUDA_ARCH — СПИСОК архитектур (86, 75;86;120, all).
                # Default "all" в Dockerfile.gpu собирает 9 архитектур (~9x дольше),
                # поэтому передаём ровно то, что заявлено в deployments/.env
                # (параметр -CudaArch перекрывает).
                # CUDA_VERSION передаём только если он задан/выведен из .env:
                # 120 (Blackwell) требует 12.8+, и это проверено выше — до сборки.
                $cppArgs = @("--build-arg", "CUDA_ARCH=$CudaArch")
                if ($CudaVersion -ne "") { $cppArgs += @("--build-arg", "CUDA_VERSION=$CudaVersion") }
                if ($CudaBase -ne "") { $cppArgs += @("--build-arg", "CUDA_BASE=$CudaBase") }
                & $dockerBin build @idArgs @cppArgs -t $imageRef -f docker/cppworker/Dockerfile.gpu .
            }
            "agent" {
                # Продовый стек использует GPU-агента (nvidia runtime) → target agent-gpu.
                & $dockerBin build @idArgs -t $imageRef -f docker/agent/Dockerfile --target agent-gpu --build-arg ENABLE_NVML=true .
            }
            "webui" {
                # VERSION попадает и в config.js (window.WEBUI_CONFIG.VERSION), и —
                # благодаря R83 — в токен cache-busting `?v=` внутри образа, поэтому
                # HTML при выпуске править не нужно.
                & $dockerBin build @idArgs --build-arg RELEASE=1 -t $imageRef -f docker/webui/Dockerfile .
            }
            "mediaworker" {
                # R-Media: прямой docker build (не compose-цель), как у балансера:
                # у образа нет вариантов движка/CUDA, поэтому @idArgs достаточно —
                # SERVICE/VERSION/IMAGE_TAG внутри него (Get-BuildArgLinesR486).
                & $dockerBin build @idArgs -t $imageRef -f docker/mediaworker/Dockerfile .
            }
            "studio2dworker" {
                # R1017: тот же прямой Go-билд, что у mediaworker: без CUDA/Python.
                & $dockerBin build @idArgs -t $imageRef -f docker/studio2dworker/Dockerfile .
            }
            "imageworker" {
                # Образ imageworker собирается ЦЕЛЬЮ compose: вариант движка
                # (CUDA/Vulkan) и CUDA_ARCH задаются переменными IMAGE_WORKER_* в
                # deployments/.env, поэтому дублировать их здесь не нужно.
                #
                # Тег передаём через окружение процесса, а не только через .env:
                # compose отдаёт переменным окружения приоритет над .env, а запись
                # тега в .env идёт ПОСЛЕ сборки — иначе образ собрался бы со старым
                # тегом, и `up -d` не пересоздал бы контейнер.
                #
                # R591 (2026-11-19): ИДЕНТИЧНОСТЬ ТОЖЕ ЧЕРЕЗ ОКРУЖЕНИЕ.
                #
                # ЖИВОЙ ОТКАЗ (выпуск r261119-r590). Здесь выставлялся только
                # IMAGE_WORKER_TAG, а compose берёт остальную идентичность из
                # окружения процесса (`args: GIT_COMMIT: ${GIT_COMMIT:-}` и т.д. в
                # deployments/docker-compose.stack.yml). Переменных не было → в
                # образе не оказалось меток `ru.ollamalegion.git.commit` и `created`,
                # и страховка R493/15b отказалась писать манифест:
                #   «R493/15b: манифест выпуска неполный — записи нет.
                #    - imageworker: нет commit в OCI-метках образа …»
                # То есть образ собирался, а выпуск не фиксировался: «что раскатано»
                # оставалось неизвестным. Остальные сервисы от этого не страдали —
                # они получают идентичность флагами `docker build @idArgs`.
                #
                # Значения берём из того же $identity (Get-BuildIdentity), что и
                # $idArgs, — одно число, один источник. Прежние значения окружения
                # сохраняются и возвращаются в finally: иначе подменённый
                # BUILD_AUTHOR/GIT_COMMIT утёк бы в последующие сборки этого запуска.
                $identityEnvNames = @('IMAGE_WORKER_TAG', 'GIT_COMMIT', 'GIT_COMMIT_FULL',
                                      'GIT_COMMIT_DATE', 'BUILD_DATE', 'BUILD_AUTHOR')
                $identityEnvPrev = @{}
                foreach ($n in $identityEnvNames) {
                    $identityEnvPrev[$n] = [Environment]::GetEnvironmentVariable($n)
                }
                Push-Location $envDir
                try {
                    $env:IMAGE_WORKER_TAG = $s.ImageTag
                    $env:GIT_COMMIT = $identity.GitCommit
                    $env:GIT_COMMIT_FULL = $identity.GitCommitFull
                    $env:GIT_COMMIT_DATE = $identity.GitCommitDate
                    $env:BUILD_DATE = $identity.BuildDate
                    $env:BUILD_AUTHOR = $identity.Author
                    & $dockerBin compose -f $ComposeFile --profile worker build imageworker
                } finally {
                    foreach ($n in $identityEnvNames) {
                        $prevValue = $identityEnvPrev[$n]
                        if ($null -eq $prevValue) {
                            Remove-Item "Env:$n" -ErrorAction SilentlyContinue
                        } else {
                            Set-Item "Env:$n" $prevValue
                        }
                    }
                    Pop-Location
                }
            }
            "trainer" {
                # R853: тренажёр — compose-цель (target torch): в образе python +
                # torch, вариант задаётся Dockerfile, а не аргументами одной
                # команды. Идентичность, как у imageworker, идёт через ОКРУЖЕНИЕ
                # процесса: compose читает `${GIT_COMMIT:-...}` из env, а не из
                # аргументов docker build. Тег — тоже через env, потому что
                # запись TRAINER_TAG в .env идёт ПОСЛЕ сборки: иначе образ
                # собрался бы со старым тегом и `up -d` не пересоздал бы
                # контейнер (ровно этот отказ был у imageworker в R591).
                $identityEnvNames = @('TRAINER_TAG', 'GIT_COMMIT', 'GIT_COMMIT_FULL',
                                      'GIT_COMMIT_DATE', 'BUILD_DATE', 'BUILD_AUTHOR')
                $identityEnvPrev = @{}
                foreach ($n in $identityEnvNames) {
                    $identityEnvPrev[$n] = [Environment]::GetEnvironmentVariable($n)
                }
                Push-Location $envDir
                try {
                    $env:TRAINER_TAG = $s.ImageTag
                    $env:GIT_COMMIT = $identity.GitCommit
                    $env:GIT_COMMIT_FULL = $identity.GitCommitFull
                    $env:GIT_COMMIT_DATE = $identity.GitCommitDate
                    $env:BUILD_DATE = $identity.BuildDate
                    $env:BUILD_AUTHOR = $identity.Author
                    & $dockerBin compose -f $ComposeFile --profile train build trainer
                } finally {
                    foreach ($n in $identityEnvNames) {
                        $prevValue = $identityEnvPrev[$n]
                        if ($null -eq $prevValue) {
                            Remove-Item "Env:$n" -ErrorAction SilentlyContinue
                        } else {
                            Set-Item "Env:$n" $prevValue
                        }
                    }
                    Pop-Location
                }
            }
            "gguf-reexport" {                # R709: опциональный модуль ре-экспорта GGUF. Собирается обычным
                # `docker build`, а не compose-целью: вариантов сборки у него два
                # (light по умолчанию, full с torch), и оба выражаются аргументами
                # одной команды — compose-цель нужна была imageworker'у из-за
                # множества IMAGE_WORKER_* переменных.
                #
                # Идентичность: @idArgs уже содержит LLAMA_BUILD/LLAMA_BUILD_DATE
                # (build-identity.ps1 считает их и для этого сервиса: конвертер
                # берётся из того же сабмодуля c/llama.cpp), поэтому
                # /api/reexport/capabilities назовёт версию конвертера из образа.
                #
                # torch НЕ ставится по умолчанию: светлый образ собирается без
                # сети на pip и умеет метаданные/переупаковку. Полный ре-экспорт
                # включается осознанно: GGUF_REEXPORT_WITH_TORCH=1 в окружении.
                $reexportTarget = "light"
                $reexportArgs = @()
                if ($env:GGUF_REEXPORT_WITH_TORCH -eq "1") {
                    $reexportTarget = "full"
                    $reexportArgs += @("--build-arg", "WITH_TORCH=1")
                }
                & $dockerBin build @idArgs @reexportArgs -t $imageRef `
                    -f docker/gguf-reexport/Dockerfile --target $reexportTarget .
            }
        }
        if ($LASTEXITCODE -ne 0) {
            throw "[$svc] docker build failed (exit $LASTEXITCODE) — .env НЕ изменён, ничего не раскатано"
        }
    }

    if ($DryRun) {
        # Сухой прогон: печатаем, что было бы записано, и не трогаем стенд.
        Write-Host ("DRY: тег {0}={1} (алиас {2})" -f $s.Var, $s.ImageTag, $s.Alias) -ForegroundColor Yellow
        continue
    }

    if (-not $NoAlias) {
        # «Последний» тег-алиас — через общий helper (для cppworker он вариантный,
        # см. lib-image-tags.ps1: plain `latest` перезаписывается сборкой другого
        # варианта, потому что cpu/stub/gpu-* делят один репозиторий).
        Add-ImageAlias -ImageRef $imageRef -AliasRef (Resolve-ImageRef -Prefix $registryPrefix -Name $s.Repo -Tag $s.Alias)
    }

    $imgID = Get-ImageID -ImageRef $imageRef
    $results += [pscustomobject]@{
        service  = $svc
        variable = $s.Var
        image    = $imageRef
        imageTag = $s.ImageTag
        imageId  = $imgID
        alias    = if ($NoAlias) { "" } else { Resolve-ImageRef -Prefix $registryPrefix -Name $s.Repo -Tag $s.Alias }
    }
}

# --- DryRun: дальше ничего не делаем ---------------------------------------
# Проверка проводки идентичности не должна ни переписывать .env/манифест, ни
# раскатывать контейнеры. Раньше сюда доходило и меняло манифест на dry-run тег.
if ($DryRun) {
    Write-Host ""
    Write-Host "DRY: сборка не выполнялась; теги в deployments/.env, release-manifest.json и раскатка НЕ менялись." -ForegroundColor Yellow
    exit 0
}

# --- фиксируем теги в deployments/.env -------------------------------------
# Это ЕДИНСТВЕННОЕ место, где хранится «что раскатано»: compose интерполирует
# ${VAR:-default} именно из .env (env_file на подстановку не влияет).
Write-Host ""
foreach ($r in $results) {
    # R83: compose сам добавляет префикс `gpu-` к CPPWORKER_GPU_TAG
# (`image: ollama-legion/cppworker:gpu-${CPPWORKER_GPU_TAG:-...}`), поэтому в .env
# пишем тег БЕЗ него — иначе получается образ `gpu-gpu-<tag>` и расходится с
# манифестом/check-image-tags.ps1.
Set-ImageTagVar -VariableName $r.variable -Value ($r.imageTag -replace '^gpu-', '') -EnvDir $envDir
}

# --- деплой ----------------------------------------------------------------
# R853: профили раскатки = базовый профиль + профиль КАЖДОГО опционального
# модуля, который реально выпускается. Без этого `-Services trainer` записал бы
# тег, но `--profile full up -d` не поднял бы контейнер (у тренера профиль
# train), и «выпуск прошёл» означало бы «контейнер не пересоздан».
$deployProfiles = @($ComposeProfile -split ',' | ForEach-Object { $_.Trim() } | Where-Object { $_ -ne '' })
$profileByService = @{ 'mediaworker' = 'media'; 'trainer' = 'train'; 'gguf-reexport' = 'reexport'; 'studio2dworker' = 'studio2d' }
foreach ($svc in $Services) {
    $moduleProfile = $profileByService[$svc]
    if ($moduleProfile -and ($deployProfiles -notcontains $moduleProfile)) {
        $deployProfiles += $moduleProfile
    }
}

if (-not $NoDeploy) {
    Push-Location $envDir
    try {
        $profileArgs = @()
        foreach ($p in $deployProfiles) { $profileArgs += @('--profile', $p) }
        Write-Host ""
        Write-Host ("docker compose -f {0} {1} up -d (пересоздание изменённых сервисов) ..." -f
            $ComposeFile, (($deployProfiles | ForEach-Object { "--profile $_" }) -join ' ')) -ForegroundColor Cyan
        docker compose -f $ComposeFile @profileArgs up -d
        if ($LASTEXITCODE -ne 0) { throw "docker compose up failed (exit $LASTEXITCODE)" }
    } finally {
        Pop-Location
    }
}

# --- манифест --------------------------------------------------------------
# Зачем: тег в .env отвечает на вопрос «что должно быть», манифест — «чем это
# собрано». Вместе они дают воспроизводимость и откат даже после перезаписи тега
# (образ остаётся в локальном демоне по image id).
#
# R-Image follow-up (2026-10-03): манифест описывает СТЕНД, а не один запуск:
# компоненты, которых не было в этом запуске, переносятся из прошлого манифеста
# как есть (их теги в .env мы не трогали).
#
# R493/долг 15b: сама запись — в scripts/lib-release-manifest.ps1. Он же берёт
# идентичность из OCI-меток образа (не из .env и не из HEAD: образ мог быть собран
# раньше последнего коммита) и отказывается писать неполный манифест.
$builtServices = @{}
$manifestImages = @()
# R591 (2026-11-19): репозитории образов, собранных В ЭТОМ запуске.
#
# ЗАЧЕМ. Прошлый манифест (r261119-r542) записал образ imageworker под именем
# сервиса `sdworker` (внутри образа живёт бинарь sdworker, SERVICE=sdworker). В
# этом выпуске compose-сервис называется `imageworker`, поэтому перенос «тех
# сервисов, которых не было в запуске» не узнавал его по имени и добавлял ВТОРУЮ
# запись про тот же образ: `imageworker=r261119-r590` рядом с `sdworker=72ec210a`.
# Манифест начинал утверждать, что на стенде два разных image-worker'а.
# Поэтому сверяем ещё и репозиторий образа: если образ того же репозитория уже
# собран в этом запуске, запись из прошлого манифеста — устаревшая копия.
$builtImageRepos = @{}
foreach ($r in $results) {
    $builtServices[[string]$r.service] = $true
    $manifestImages += $r
    $refText = [string]$r.image
    $repoPart = ($refText -split ':')[0]
    if ($repoPart) { $builtImageRepos[$repoPart] = $true }
}
if (Test-Path $manifestPath) {
    try {
        $prevManifest = Get-Content $manifestPath -Raw | ConvertFrom-Json
        foreach ($img in @($prevManifest.images)) {
            if (-not $img -or -not $img.service) { continue }
            if ($builtServices.ContainsKey([string]$img.service)) { continue }
            $prevRepo = ([string]$img.image -split ':')[0]
            if ($prevRepo -and $builtImageRepos.ContainsKey($prevRepo)) {
                Write-Host ("[manifest] запись прошлого манифеста '{0}' ({1}) пропущена: образ этого репозитория собран в этом выпуске" -f $img.service, $img.image) -ForegroundColor DarkGray
                continue
            }
            $manifestImages += [pscustomobject]@{
                service  = [string]$img.service
                variable = [string]$img.variable
                image    = [string]$img.image
                imageTag = [string]$img.imageTag
                imageId  = [string]$img.imageId
                alias    = [string]$img.alias
            }
        }
    } catch {
        Write-Host "[release] предупреждение: не удалось перенести прошлый манифест ($($_.Exception.Message))" -ForegroundColor Yellow
    }
}

$gitCommit = (git rev-parse --short HEAD 2>$null | Select-Object -First 1)
# Образ мог быть вычищен prune'ом: тогда идентичность переносится из прошлого
# манифеста, но это НЕ молчаливое исключение — флаг явный.
$noIdentityRefresh = $false
foreach ($img in $manifestImages) {
    if (-not (Get-ImageIdentityR493 -ImageRef ([string]$img.image))) { $noIdentityRefresh = $true; break }
}
# R855: при -SkipBuild ничего не собиралось — «выпуском» остаётся HEAD, а
# записи образов несут свои коммиты. Передавать Services как ReleaseServices
# нельзя: проверка увидела бы «разные коммиты в одном выпуске» (это нормально
# для перепина уже раскатанных образов, но не для настоящей сборки).
$releaseServicesForManifest = if ($SkipBuild) { @() } else { $Services }
Write-ReleaseManifest -ManifestPath $manifestPath -Tag $Tag -GitCommit $gitCommit `
    -CudaArch $CudaArch -ComposeFile $ComposeFile -ComposeProfile $ComposeProfile `
    -Images $manifestImages -RepoRoot $repoRoot -ReleaseServices $releaseServicesForManifest -NoIdentityRefresh:$noIdentityRefresh | Out-Null
if ($noIdentityRefresh) {
    Write-Host "[release] внимание: часть образов отсутствует в демоне — идентичность перенесена из прошлого манифеста" -ForegroundColor Yellow
}

Write-Host ""
Write-Host "======================================================================" -ForegroundColor Cyan

Write-Host ""
Write-Host "======================================================================" -ForegroundColor Green
Write-Host "  Готово: тег $Tag" -ForegroundColor Green
Write-Host "======================================================================" -ForegroundColor Green
$results | Format-Table service, variable, image, imageId -AutoSize

Write-Host "Проверка согласованности compose и .env:"
Write-Host "  pwsh -File scripts/check-image-tags.ps1" -ForegroundColor DarkGray
Write-Host "Откат: верните нужные теги в deployments/.env и выполните"
Write-Host "  docker compose -f deployments/$ComposeFile --profile $ComposeProfile up -d" -ForegroundColor DarkGray
