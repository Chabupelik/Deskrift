$ErrorActionPreference = "Stop"

$scriptDir = Split-Path -Parent $MyInvocation.MyCommand.Path
$desktopDir = Split-Path -Parent $scriptDir
$outDll = Join-Path $desktopDir "internal\encoder\deskrift_media.dll"

$gxx = "C:\msys64\mingw64\bin\g++.exe"
if (-not (Test-Path $gxx)) {
    $cmd = Get-Command g++.exe -ErrorAction SilentlyContinue
    if ($cmd) {
        $gxx = $cmd.Source
    } else {
        throw "g++.exe not found (install MSYS2 mingw-w64-x86_64-gcc and mingw-w64-x86_64-openh264)"
    }
}

$mingwInc = "C:\msys64\mingw64\include"
$mingwLib = "C:\msys64\mingw64\lib"

$src = Join-Path $scriptDir "deskrift_media.cpp"
& $gxx -O3 -msse2 -std=c++17 -shared -s -Wall -Wextra `
    "-I$scriptDir" `
    "-I$mingwInc" `
    "$src" `
    -o "$outDll" `
    "-L$mingwLib" `
    -static-libgcc -static-libstdc++ `
    "-Wl,-Bstatic" -lopenh264 -lstdc++ -lwinpthread `
    "-Wl,-Bdynamic" -ld3d11 -ldxgi -lgdi32 -luser32

if ($LASTEXITCODE -ne 0) {
    throw "g++ failed with exit code $LASTEXITCODE"
}

Write-Host "Built $outDll ($((Get-Item $outDll).Length) bytes)"
