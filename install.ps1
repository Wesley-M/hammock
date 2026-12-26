# Hammock installer for Windows. Run in PowerShell:
#
#   irm https://raw.githubusercontent.com/Wesley-M/hammock/main/install.ps1 | iex
#
# Re-run the same line to update. To install a hammock.exe you already have:
#
#   .\install.ps1 -From C:\path\to\hammock.exe
param([string]$From = '')

$ErrorActionPreference = 'Stop'
$dir = Join-Path $env:LOCALAPPDATA 'Hammock'
$exe = Join-Path $dir 'hammock.exe'
New-Item -ItemType Directory -Force $dir | Out-Null

# The running agent locks its own file; stop it before replacing it.
Get-Process hammock -ErrorAction SilentlyContinue | Stop-Process -Force
Start-Sleep -Milliseconds 600

if ($From) {
    Copy-Item $From $exe -Force
} else {
    $url = 'https://github.com/Wesley-M/hammock/releases/latest/download/hammock.exe'
    Write-Host 'Downloading Hammock...'
    try {
        $ProgressPreference = 'SilentlyContinue'
        Invoke-WebRequest $url -OutFile $exe -UseBasicParsing
    } catch {
        Write-Host "Couldn't download $url"
        Write-Host 'If the repository is private, download hammock.exe from its Releases page and run:'
        Write-Host '  .\install.ps1 -From <path to hammock.exe>'
        exit 1
    }
}

# Piping makes PowerShell wait for the program and show what it prints.
& $exe install | Out-Host
