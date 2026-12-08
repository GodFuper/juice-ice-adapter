param(
    [switch]$SkipE2E,
    [switch]$SkipDocs
)

$ErrorActionPreference = "Stop"

cmake --build --preset windows-x64-release
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

ctest --test-dir build/windows-x64-release -C Release --output-on-failure
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

function Test-DocUrls {
    if (-not (Test-Path "docs/urls.txt")) { return }
    $pageAnchors = @{}
    $missing = @()
    foreach ($entry in (Get-Content "docs/urls.txt")) {
        if ([string]::IsNullOrWhiteSpace($entry)) { continue }
        $parts = $entry -split "#", 2
        $relPath = $parts[0]
        $fullPath = Join-Path "docs" $relPath
        if (-not (Test-Path $fullPath)) {
            $missing += $entry
            continue
        }
        if ($parts.Count -eq 2) {
            if (-not $pageAnchors.ContainsKey($relPath)) {
                $anchors = [System.Collections.Generic.HashSet[string]]::new()
                $counts = @{}
                $inCode = $false
                foreach ($line in (Get-Content $fullPath -Encoding UTF8)) {
                    if ($line.Trim().StartsWith('```')) { $inCode = -not $inCode; continue }
                    if ($inCode) { continue }
                    if ($line -match '^#{1,6}\s+(.+?)\s*$') {
                        $s = $Matches[1].Trim().ToLowerInvariant()
                        $s = [regex]::Replace($s, '[^\w\s-]', '') -replace ' ', '-'
                        $n = if ($counts.ContainsKey($s)) { $counts[$s] } else { 0 }
                        $counts[$s] = $n + 1
                        $slug = if ($n -gt 0) { "$s-$n" } else { $s }
                        [void]$anchors.Add($slug)
                    }
                }
                $pageAnchors[$relPath] = $anchors
            }
            if (-not $pageAnchors[$relPath].Contains($parts[1])) {
                $missing += $entry
            }
        }
    }
    if ($missing.Count -gt 0) {
        Write-Error ("docs/urls.txt has stale URLs (update docs/urls.txt or restore headings): " + ($missing -join ", "))
        exit 1
    }
}

Test-DocUrls

if (-not $SkipE2E) {
    $goCmd = Get-Command go -ErrorAction SilentlyContinue
    if ($null -eq $goCmd) {
        Write-Warning "Go not found in PATH; skipping tests/e2e (pass -SkipE2E to silence)."
    } else {
        $adapterExe = (Resolve-Path "build/windows-x64-release/Release/juice-ice-adapter.exe").Path
        Push-Location tests/e2e
        try {
            $env:JUICE_ADAPTER_EXE = $adapterExe
            & $goCmd.Source test ./...
            if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
        } finally {
            Pop-Location
        }
    }
}

if (-not $SkipDocs) {
    $pythonExe = $null
    foreach ($candidate in @("python", "python3", "py")) {
        $cmd = Get-Command $candidate -ErrorAction SilentlyContinue
        if ($null -ne $cmd -and $cmd.Source -notlike "*\WindowsApps\*") {
            $pythonExe = $cmd.Source
            break
        }
    }
    if ($null -eq $pythonExe) {
        Write-Error "Python 3 not found in PATH (skipping WindowsApps alias). Install Python or pass -SkipDocs."
        exit 1
    }
    if ([System.IO.Path]::GetFileNameWithoutExtension($pythonExe) -eq "py") {
        & $pythonExe -3 scripts/check-docs.py --compile-examples
    } else {
        & $pythonExe scripts/check-docs.py --compile-examples
    }
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
}
