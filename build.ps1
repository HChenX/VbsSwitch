# VbsSwitch 构建脚本
# 用法: powershell -ExecutionPolicy Bypass -File .\build.ps1 [-Test] [-SkipHashCheck]
param(
    [switch]$Test,
    [switch]$SkipHashCheck
)

$ErrorActionPreference = "Stop"
try { [Console]::OutputEncoding = [Text.Encoding]::UTF8 } catch { }

$GoVersion = "1.27.4"
$root  = Split-Path -Parent $MyInvocation.MyCommand.Path
$dist  = Join-Path $root "dist"
$tool  = Join-Path $root ".toolchain"
$zip   = Join-Path $tool "go.zip"
$zipName = "go$GoVersion.windows-amd64.zip"
$minZipBytes = 50MB

function Step($msg) { Write-Host "==> $msg" -ForegroundColor Cyan }
function Fail($msg) { Write-Host $msg -ForegroundColor Red; exit 1 }

function Get-GoVersionInfo($exe) {
    try {
        $out = & $exe version 2>&1
        if ($LASTEXITCODE -ne 0) { return $null }
        $m = [regex]::Match("$out", 'go(\d+)\.(\d+)')
        if (-not $m.Success) { return $null }
        return @{ Major = [int]$m.Groups[1].Value; Minor = [int]$m.Groups[2].Value; Text = "$out".Trim() }
    } catch { return $null }
}

function Test-VersionAtLeast($info, $major, $minor) {
    if ($null -eq $info) { return $false }
    if ($info.Major -gt $major) { return $true }
    if ($info.Major -lt $major) { return $false }
    return $info.Minor -ge $minor
}

# ---------- 读取 go.mod 要求的最低 Go 版本 ----------
$goModPath = Join-Path $root "go.mod"
if (-not (Test-Path $goModPath)) { Fail "找不到 go.mod" }
$goMod = Get-Content $goModPath -Raw
$m = [regex]::Match($goMod, '(?m)^go\s+(\d+)\.(\d+)')
if (-not $m.Success) { Fail "go.mod 中没有 go 指令" }
$minMajor = [int]$m.Groups[1].Value
$minMinor = [int]$m.Groups[2].Value

# ---------- 1. 找可用的 Go ----------
$goExe = $null
$cmd = Get-Command go -ErrorAction SilentlyContinue
if ($cmd) {
    $info = Get-GoVersionInfo $cmd.Source
    if (Test-VersionAtLeast $info $minMajor $minMinor) {
        $goExe = $cmd.Source
        Write-Host "    使用 PATH 中的 Go: $($info.Text)"
    } else {
        Write-Host "    PATH 中的 Go 版本不满足 go.mod 要求（需要 $minMajor.$minMinor+），改用项目内工具链" -ForegroundColor Yellow
    }
}
if (-not $goExe) {
    $cand = Join-Path $tool "go\bin\go.exe"
    if (Test-Path $cand) {
        $info = Get-GoVersionInfo $cand
        if ($null -ne $info -and $info.Text -like "*go$GoVersion*") {
            $goExe = $cand
        } else {
            Write-Host "    项目内工具链不可用或版本不符，准备重新下载" -ForegroundColor Yellow
            Remove-Item (Join-Path $tool "go") -Recurse -Force -ErrorAction SilentlyContinue
        }
    }
}

# ---------- 2. 准备并校验工具链压缩包 ----------
if (-not $goExe) {
    Step "未找到可用 Go，准备下载 $zipName（约 75 MB，仅解压到 .toolchain，不修改系统环境）"
    New-Item -ItemType Directory -Path $tool -Force | Out-Null

    $needDownload = $true
    if ((Test-Path $zip) -and ((Get-Item $zip).Length -ge $minZipBytes)) {
        $needDownload = $false
        Write-Host "    复用已有 $zip"
    }
    if ($needDownload) {
        $mirrors = @(
            "https://go.dev/dl/$zipName",
            "https://golang.google.cn/dl/$zipName",
            "https://mirrors.aliyun.com/golang/$zipName",
            "https://dl.google.com/go/$zipName"
        )
        $ok = $false
        foreach ($u in $mirrors) {
            Write-Host "    尝试 $u"
            Remove-Item $zip -ErrorAction SilentlyContinue
            & curl.exe -L --fail -s -S --retry 2 --connect-timeout 20 -o $zip $u
            if ($LASTEXITCODE -eq 0 -and (Test-Path $zip)) {
                $len = (Get-Item $zip).Length
                if ($len -ge $minZipBytes) { Write-Host ("    下载完成: {0:N0} 字节" -f $len); $ok = $true; break }
            }
        }
        if (-not $ok) { Fail "下载失败：请手动下载 $zipName 放到 $zip 后重试" }
    }

    # 无论新下载还是复用，都按官方清单校验（除非显式跳过）。
    if (-not $SkipHashCheck) {
        $sha = $null
        try {
            $json = Invoke-RestMethod "https://go.dev/dl/?mode=json" -TimeoutSec 30
            foreach ($rel in $json) {
                foreach ($f in $rel.files) {
                    if ($f.filename -eq $zipName) { $sha = $f.sha256; break }
                }
                if ($sha) { break }
            }
        } catch { $sha = $null }
        if (-not $sha) {
            Fail "无法获取 $zipName 的官方 SHA256。请检查网络，或使用 -SkipHashCheck 跳过校验。"
        }
        $actual = (Get-FileHash $zip -Algorithm SHA256).Hash.ToLower()
        if ($actual -ne $sha.ToLower()) {
            Remove-Item $zip -ErrorAction SilentlyContinue
            Fail "SHA256 校验失败！期望 $sha，实际 $actual"
        }
        Write-Host "    SHA256 校验通过"
    } else {
        Write-Host "    已按 -SkipHashCheck 跳过 SHA256 校验" -ForegroundColor Yellow
    }

    Step "解压工具链"
    Remove-Item (Join-Path $tool "go") -Recurse -Force -ErrorAction SilentlyContinue
    if (Get-Command tar -ErrorAction SilentlyContinue) {
        & tar -xf $zip -C $tool
        if ($LASTEXITCODE -ne 0) { Fail "tar 解压失败（工具链不完整）" }
    } else {
        Expand-Archive -Path $zip -DestinationPath $tool -Force
    }
    $goExe = Join-Path $tool "go\bin\go.exe"
    if (-not (Test-Path $goExe)) { Fail "解压后找不到 go.exe" }
    $info = Get-GoVersionInfo $goExe
    if ($null -eq $info -or $info.Text -notlike "*go$GoVersion*") {
        Remove-Item (Join-Path $tool "go") -Recurse -Force -ErrorAction SilentlyContinue
        Fail "工具链校验失败：解压后的 Go 不是 $GoVersion"
    }
}

$env:PATH = (Split-Path -Parent $goExe) + ";" + $env:PATH
$env:GOOS = "windows"
$env:GOARCH = "amd64"
$env:CGO_ENABLED = "0"

Write-Host ("==> 使用 Go: " + (& $goExe version)) -ForegroundColor Cyan

# ---------- 3. vet / test / build ----------
Push-Location $root
try {
    Step "go vet"
    & $goExe vet ./...
    if ($LASTEXITCODE -ne 0) { Fail "go vet 失败" }

    if ($Test) {
        Step "go test"
        & $goExe test ./...
        if ($LASTEXITCODE -ne 0) { Fail "go test 失败" }
    }

    Step "go build"
    New-Item -ItemType Directory -Path $dist -Force | Out-Null
    $out = Join-Path $dist "VbsSwitch.exe"
    & $goExe build -trimpath -ldflags "-s -w" -o $out ./cmd/vbsswitch
    if ($LASTEXITCODE -ne 0) { Fail "构建失败" }

    $fi = Get-Item $out
    Write-Host ("构建成功: {0}  {1:N0} 字节" -f $fi.FullName, $fi.Length) -ForegroundColor Green
    # 低完整性构建（沙箱/受限终端）会让产物继承 Low 完整性标签，Windows 会强制以 Low 权限运行。
    $groups = (& whoami /groups) -join [Environment]::NewLine
    if ($groups -match 'Mandatory Label\\Low') {
        Write-Host "    警告: 当前构建进程处于 Low 完整性，产物会带 Low 标签，运行时会被 Windows 降权。" -ForegroundColor Yellow
        $oldEap = $ErrorActionPreference
        $ErrorActionPreference = 'Continue'
        & icacls $out /setintegritylevel High 2>&1 | Out-Null
        $icaclsExit = $LASTEXITCODE
        $ErrorActionPreference = $oldEap
        if ($icaclsExit -eq 0) {
            Write-Host "    已将 exe 完整性标签设为 High" -ForegroundColor Yellow
        } else {
            Write-Host "    无法自动修正完整性标签。请在普通管理员控制台执行下列之一：" -ForegroundColor Yellow
        Write-Host "      icacls $out /setintegritylevel High" -ForegroundColor Yellow
        Write-Host "      或重新从 High 控制台构建（产物会继承 High 标签）" -ForegroundColor Yellow
        }
    }
} finally {
    Pop-Location
}