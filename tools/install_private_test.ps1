param([Parameter(Mandatory = $true)][string]$WarbandDir)
$ErrorActionPreference = "Stop"
$root = (Resolve-Path -LiteralPath $WarbandDir).Path
$source = Join-Path $PSScriptRoot "Modules\CoopCampaignX"
$nativeMap = Join-Path $root "Modules\Native\map.txt"
$destination = Join-Path $root "Modules\CoopCampaignX"
$manifest = Get-Content -LiteralPath (Join-Path $source "build-manifest.json") -Raw | ConvertFrom-Json

if ($manifest.channel -cne "experimental" -or $manifest.protocol -ne 66 -or !$manifest.files.'CoopCampaignXLauncher.exe') {
    throw "X1 requires an Experimental manifest and launcher."
}
if (-not (Test-Path -LiteralPath (Join-Path $root "mb_warband.exe") -PathType Leaf)) {
    throw "Select the root of an installed copy of Mount & Blade: Warband."
}
if (-not (Test-Path -LiteralPath $nativeMap -PathType Leaf) -or
    (Get-FileHash -LiteralPath $nativeMap -Algorithm SHA256).Hash -ine $manifest.files.'map.txt') {
    throw "The local Native map does not match the required Warband installation."
}
if (Test-Path -LiteralPath $destination) {
    throw "Modules\CoopCampaignX already exists. Move it to a backup location before installing."
}
foreach ($entry in $manifest.files.PSObject.Properties) {
    if ($entry.Name -eq "map.txt") { continue }
    $path = Join-Path $source $entry.Name
    if ((Get-FileHash -LiteralPath $path -Algorithm SHA256).Hash -ine $entry.Value) {
        throw "Archive file differs from the validated build: $($entry.Name)"
    }
}
Copy-Item -LiteralPath $source -Destination $destination -Recurse
Copy-Item -LiteralPath $nativeMap -Destination (Join-Path $destination "map.txt")
# Warband loads game_strings.csv. Keep the installed Native language assets local.
$nativeStrings = Join-Path $root "Modules\Native\languages\tr\game_strings.csv"
$extraStrings = Join-Path $destination "languages\tr\strings.csv"
$rows = [IO.File]::ReadAllLines($extraStrings)
$keys = @{}
foreach ($row in $rows) { $keys[$row.Split('|')[0]] = $true }
if (Test-Path -LiteralPath $nativeStrings -PathType Leaf) {
    $rows += @([IO.File]::ReadAllLines($nativeStrings) | Where-Object { -not $keys.ContainsKey($_.Split('|')[0]) })
}
[IO.File]::WriteAllLines((Join-Path $destination "languages\tr\game_strings.csv"), $rows, [Text.Encoding]::UTF8)
Write-Output "Installed the private test in $destination. Start CoopCampaignXLauncher.exe there with Steam running."
