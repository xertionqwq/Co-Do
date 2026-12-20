# Co-Do M0 本地开发一键启动脚本（兼容 Windows PowerShell 5.1 与 PowerShell 7+）
# 用法：在仓库根目录运行 .\scripts\dev.ps1
#       支持参数 -CheckOnly（仅检查环境与端口，不启动服务）

param(
    [switch]$CheckOnly
)

$ErrorActionPreference = 'Stop'

# 定位仓库根目录（scripts/ 的上一级）
$RepoRoot = Split-Path -Parent $PSScriptRoot
$BackendDir = Join-Path $RepoRoot 'backend'
$FrontendDir = Join-Path $RepoRoot 'frontend'
$TmpDir = Join-Path $RepoRoot 'tmp'
$ServerExe = Join-Path $TmpDir 'codo-server.exe'
$ViteBin = Join-Path $FrontendDir 'node_modules\vite\bin\vite.js'

if (-not (Test-Path (Join-Path $BackendDir 'go.mod')) -or -not (Test-Path (Join-Path $FrontendDir 'package.json'))) {
    Write-Error "未检测到完整的 backend/ 或 frontend/ 目录，请确认在 Co-Do 仓库内运行。"
    exit 1
}

# 读取后端端口：进程环境变量 > 仓库根目录 .env > 默认 8080
$BackendPort = $env:CODO_PORT
if ([string]::IsNullOrWhiteSpace($BackendPort)) {
    $EnvFile = Join-Path $RepoRoot '.env'
    if (Test-Path $EnvFile) {
        foreach ($raw in Get-Content $EnvFile -Encoding UTF8) {
            $line = $raw.Trim()
            if ($line -eq '' -or $line.StartsWith('#')) { continue }
            $idx = $line.IndexOf('=')
            if ($idx -gt 0 -and $line.Substring(0, $idx).Trim() -eq 'CODO_PORT') {
                $BackendPort = $line.Substring($idx + 1).Trim().Trim('"', "'")
                break
            }
        }
    }
}
if ([string]::IsNullOrWhiteSpace($BackendPort)) {
    $BackendPort = '8080'
}
$BackendPortInt = [int]$BackendPort
$FrontendPort = 5173

function Get-PortOwner([int]$Port) {
    $conn = Get-NetTCPConnection -LocalAddress '127.0.0.1' -LocalPort $Port -State Listen -ErrorAction SilentlyContinue | Select-Object -First 1
    if ($null -eq $conn) { return $null }
    $proc = Get-Process -Id $conn.OwningProcess -ErrorAction SilentlyContinue
    return [PSCustomObject]@{
        Port = $Port
        PID  = $conn.OwningProcess
        Name = if ($proc) { $proc.ProcessName } else { 'unknown' }
    }
}

Write-Host "=== Co-Do 本地开发环境检查 ===" -ForegroundColor Cyan
Write-Host ("仓库根目录 : {0}" -f $RepoRoot)
Write-Host ("Go 版本    : {0}" -f (go version))
Write-Host ("Node 版本  : {0}" -f (node -v))
Write-Host ("pnpm 版本  : {0}" -f (pnpm -v))
Write-Host ("后端目标   : http://127.0.0.1:{0}" -f $BackendPortInt)
Write-Host ("前端目标   : http://127.0.0.1:{0}" -f $FrontendPort)

$portConflict = $false
foreach ($p in @($BackendPortInt, $FrontendPort)) {
    $owner = Get-PortOwner $p
    if ($null -ne $owner) {
        Write-Warning ("端口 {0} 已被占用（进程：{1}，PID：{2}）。可用 Stop-Process -Id {2} -Force 结束或修改 CODO_PORT。" -f $owner.Port, $owner.Name, $owner.PID)
        $portConflict = $true
    }
}

if (-not (Test-Path $ViteBin)) {
    Write-Warning "尚未安装前端依赖，请先执行：cd frontend; pnpm install"
    if (-not $CheckOnly) { exit 1 }
}

if ($CheckOnly) {
    Write-Host "环境检查完成（-CheckOnly 模式，未拉起服务）。" -ForegroundColor Green
    exit 0
}

if ($portConflict) {
    Write-Host "存在端口冲突，已中止启动。" -ForegroundColor Red
    exit 1
}

# 先编译原生 Go 可执行文件到 tmp/（已在 .gitignore 忽略），避免 go run 产生无法回收的临时子进程
Write-Host ""
Write-Host "正在编译 Go 后端..." -ForegroundColor Cyan
New-Item -ItemType Directory -Force -Path $TmpDir | Out-Null
Push-Location $BackendDir
try {
    & go build -o $ServerExe ./cmd/server
    if ($LASTEXITCODE -ne 0) {
        Write-Error "Go 后端编译失败。"
        exit $LASTEXITCODE
    }
} finally {
    Pop-Location
}

Write-Host "正在启动 Go 后端与 Vite 前端（按 Ctrl+C 将自动停止两个服务）..." -ForegroundColor Green
Write-Host ("前端地址     : http://127.0.0.1:{0}" -f $FrontendPort) -ForegroundColor Cyan
Write-Host ("后端健康检查 : http://127.0.0.1:{0}/api/health" -f $BackendPortInt) -ForegroundColor Cyan

$backendProc = $null
$frontendProc = $null

function Stop-ProcTree($Proc) {
    if ($null -eq $Proc) { return }
    try {
        if (-not $Proc.HasExited) {
            & taskkill /PID $Proc.Id /T /F 2>$null | Out-Null
        }
    } catch {
        # 进程已退出时忽略
    }
}

try {
    # 直接启动原生 Win32 可执行文件（codo-server.exe 与 node.exe），彻底规避 pnpm.ps1 的 Win32 启动报错及孤儿进程问题
    $backendProc = Start-Process -FilePath $ServerExe `
        -WorkingDirectory $RepoRoot `
        -PassThru -NoNewWindow

    $frontendProc = Start-Process -FilePath 'node' `
        -ArgumentList @('node_modules\vite\bin\vite.js') `
        -WorkingDirectory $FrontendDir `
        -PassThru -NoNewWindow

    while (-not $backendProc.HasExited -and -not $frontendProc.HasExited) {
        Start-Sleep -Milliseconds 400
    }
} finally {
    Write-Host "`n正在停止 Co-Do 开发服务并释放端口..." -ForegroundColor Yellow
    Stop-ProcTree $backendProc
    Stop-ProcTree $frontendProc
    Write-Host "已清理退出。" -ForegroundColor Green
}
