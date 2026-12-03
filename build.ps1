# VbsSwitch 构建脚本
# 用法: powershell -ExecutionPolicy Bypass -File .\build.ps1 [-Test] [-SkipHashCheck]
param(
    [switch]$Test,
    [switch]$SkipHashCheck
)

$ErrorActionPreference = "Stop"
try { [Console]::OutputEncoding = [Text.Encoding]::UTF8 } catch { }

# 固定 Go 版本，保证同环境可复现构建。
$GoVersion = "1.27.4"
$GoDownload = "go$GoVersion.windows-amd64.zip"
$root  = Split-Path -Parent $MyInvocation.MyCommand.Path
$dist  = Join-Path $root "dist"
$tool  = Join-Path $root ".toolchain"
$zip   = Join-Path $tool "go.zip"
$minZipBytes = 50MB

function Step($msg) { Write-Host "==> $msg" -ForegroundColor Cyan }
function Fail($msg) { Write-Host $msg -ForegroundColor Red; exit 1 }

function Get-GoVersionInfo($exe) {
    try {
        $out = & $exe version 2>&1
        if ($LASTEXITCODE -ne 0) { return $null }
        $m = [regex]::Match("$out", 'go(\d+)\.(\d+)(?:\.(\d+))?')
        if (-not $m.Success) { return $null }
        $patch = 0
        if ($m.Groups[3].Success) { $patch = [int]$m.Groups[3].Value }
        return @{
            Major = [int]$m.Groups[1].Value
            Minor = [int]$m.Groups[2].Value
            Patch = $patch
            Text  = "$out".Trim()
        }
    } catch { return $null }
}

function Test-ExactVersion($info) {
    if ($null -eq $info) { return $false }
    return ($info.Major -eq 1 -and "$($info.Major).$($info.Minor).$($info.Patch)" -eq $GoVersion)
}

# 读取 go.mod 要求的最低 Go 版本。
$goModPath = Join-Path $root "go.mod"
if (-not (Test-Path $goModPath)) { Fail "找不到 go.mod" }
$goMod = Get-Content $goModPath -Raw
$m = [regex]::Match($goMod, '(?m)^go\s+(\d+)\.(\d+)')
if (-not $m.Success) { Fail "go.mod 中没有 go 指令" }
$minVersion = "$($m.Groups[1].Value).$($m.Groups[2].Value)"

# 1. 选择 Go：优先 PATH 中与固定版本完全一致的 go，其次项目内工具链，最后下载。
$goExe = $null
$cmd = Get-Command go -ErrorAction SilentlyContinue
if ($cmd) {
    $info = Get-GoVersionInfo $cmd.Source
    if (Test-ExactVersion $info) {
        $goExe = $cmd.Source
        Write-Host "    使用 PATH 中的 Go: $($info.Text)"
    } else {
        Write-Host "    PATH 中的 Go 与固定版本 $GoVersion 不一致，改用项目内工具链" -ForegroundColor Yellow
    }
}
if (-not $goExe) {
    $cand = Join-Path $tool "go\bin\go.exe"
    if (Test-Path $cand) {
        if (Test-ExactVersion (Get-GoVersionInfo $cand)) {
            $goExe = $cand
        } else {
            Write-Host "    项目内工具链版本不符，准备重新下载" -ForegroundColor Yellow
            Remove-Item (Join-Path $tool "go") -Recurse -Force -ErrorAction SilentlyContinue
        }
    }
}

# 2. 准备并校验工具链压缩包。
if (-not $goExe) {
    Step "未找到 Go $GoVersion，准备下载 $GoDownload（仅解压到 .toolchain，不修改系统环境）"
    New-Item -ItemType Directory -Path $tool -Force | Out-Null

    $needDownload = $true
    if ((Test-Path $zip) -and ((Get-Item $zip).Length -ge $minZipBytes)) {
        $needDownload = $false
        Write-Host "    复用已有 $zip"
    }
    if ($needDownload) {
        $mirrors = @(
            "https://go.dev/dl/$GoDownload",
            "https://golang.google.cn/dl/$GoDownload",
            "https://mirrors.aliyun.com/golang/$GoDownload",
            "https://dl.google.com/go/$GoDownload"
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
        if (-not $ok) { Fail "下载失败：请手动下载 $GoDownload 放到 $zip 后重试" }
    }

    if (-not $SkipHashCheck) {
        $sha = $null
        try {
            $json = Invoke-RestMethod "https://go.dev/dl/?mode=json" -TimeoutSec 30
            foreach ($rel in $json) {
                foreach ($f in $rel.files) {
                    if ($f.filename -eq $GoDownload) { $sha = $f.sha256; break }
                }
                if ($sha) { break }
            }
        } catch { $sha = $null }
        if (-not $sha) {
            Fail "无法获取 $GoDownload 的官方 SHA256。请检查网络，或使用 -SkipHashCheck 跳过校验。"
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
    if (-not (Test-ExactVersion (Get-GoVersionInfo $goExe))) {
        Remove-Item (Join-Path $tool "go") -Recurse -Force -ErrorAction SilentlyContinue
        Fail "工具链校验失败：解压后的 Go 不是 $GoVersion"
    }
}

$env:PATH = (Split-Path -Parent $goExe) + ";" + $env:PATH
$env:GOOS = "windows"
$env:GOARCH = "amd64"
$env:CGO_ENABLED = "0"

# 固定使用项目内缓存与临时目录，避免默认用户目录下的 go-build/Temp 权限问题。
$env:GOCACHE = Join-Path $dist "gocache"
$env:GOPATH = Join-Path $dist "gopath"
$env:GOTMPDIR = Join-Path $dist "gotmp"
$env:TMP = Join-Path $dist "tmp"
$env:TEMP = Join-Path $dist "tmp"
foreach ($d in @($env:GOCACHE, $env:GOPATH, $env:GOTMPDIR, $env:TMP)) {
    New-Item -ItemType Directory -Path $d -Force | Out-Null
}
Write-Host "    GOCACHE: $env:GOCACHE"
Write-Host "    GOTMPDIR: $env:GOTMPDIR"

Write-Host ("==> 使用 Go: " + (& $goExe version)) -ForegroundColor Cyan
Write-Host "    go.mod 最低版本: $minVersion"

# 3. vet / test / build。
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
    if (Test-Path $out) {
        try {
            $probe = [System.IO.File]::Open($out, [System.IO.FileMode]::Open, [System.IO.FileAccess]::Write, [System.IO.FileShare]::None)
            $probe.Close()
        } catch {
            Fail "无法覆盖现有 $out（$($_.Exception.Message)）。现有产物可能带 High 完整性标签，请在普通管理员控制台运行 build.ps1 重新构建。"
        }
    }
    & $goExe build -trimpath -buildvcs=false -ldflags "-s -w" -o $out ./cmd/vbsswitch
    if ($LASTEXITCODE -ne 0) { Fail "构建失败" }

    $wantVer = $null
    $verMatch = [regex]::Match((Get-Content (Join-Path $root "cmd\vbsswitch\main.go") -Raw), 'appVer\s*=\s*"([^"]+)"')
    if ($verMatch.Success) { $wantVer = $verMatch.Groups[1].Value }
    $gotVer = ((& $out --version) -join "").Trim()
    if ($wantVer -and ($gotVer -notmatch [regex]::Escape($wantVer))) {
        Fail "产物版本与源码不一致：源码 $wantVer，产物 $gotVer"
    }

    $fi = Get-Item $out
    Write-Host ("构建成功: {0}  {1:N0} 字节  版本: {2}" -f $fi.FullName, $fi.Length, $gotVer) -ForegroundColor Green

    # 工作目录可能带 Low 完整性继承标签，即使管理员构建，新产物也会继承 Low。
    # 因此无论当前会话完整性如何，都显式尝试把产物标签设为 High。
    $groups = (& whoami /groups) -join [Environment]::NewLine
    $integrity = "未知"
    if ($groups -match 'Mandatory Label\\High') { $integrity = "High/以上" }
    elseif ($groups -match 'Mandatory Label\\Low') { $integrity = "Low" }
    Write-Host "    当前会话完整性: $integrity"

    $oldEap = $ErrorActionPreference
    $ErrorActionPreference = 'Continue'
    & icacls $out /setintegritylevel High 2>&1 | Out-Null
    $icaclsExit = $LASTEXITCODE
    $ErrorActionPreference = $oldEap
    if ($icaclsExit -eq 0) {
        Write-Host "    已将 exe 完整性标签设为 High" -ForegroundColor Green
    } else {
        Write-Host "    警告: 无法设置 exe 的 High 完整性标签（当前会话可能不是管理员/High）。" -ForegroundColor Yellow
        Write-Host "    请以管理员身份打开 cmd 后重新运行 build.ps1；或在管理员控制台执行：" -ForegroundColor Yellow
        Write-Host "      icacls $out /setintegritylevel High" -ForegroundColor Yellow
        Write-Host "    说明: 本目录带 Low 完整性继承标签时，新建产物会继承 Low，必须显式提升。" -ForegroundColor Yellow
    }
} finally {
    Pop-Location
}
