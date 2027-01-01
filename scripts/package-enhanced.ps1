# Run from PowerShell 7 after building frontend/dist. Only pinned archives enter the package.
$ErrorActionPreference = 'Stop'
Set-Location (Join-Path $PSScriptRoot '..')
$env:CGO_ENABLED = '0'
$version = (Get-Content -Raw VERSION).Trim()
if ($version -notmatch '^\d+\.\d+\.\d+-jamyiz\.\d+$') { throw 'Expected x.y.z-jamyiz.N in VERSION' }
if (!(Test-Path frontend/dist/index.html)) { throw 'Build the frontend first' }
$pin = Get-Content -Raw build/mpv/runtime.json | ConvertFrom-Json
$mi = Get-Content -Raw runtime/mediainfo/SOURCE.txt
$miURL = [regex]::Match($mi, '(?m)^Download: (https://\S+)').Groups[1].Value
$miHash = [regex]::Match($mi, '(?m)^Zip SHA-256: ([A-Fa-f0-9]{64})').Groups[1].Value
$cache = New-Item -ItemType Directory -Force dist/pinned
$stage = New-Item -ItemType Directory -Path "dist/stage-$([guid]::NewGuid())"
$out = New-Item -ItemType Directory -Force dist/release

function Assert-FileDigest($path, $expected) {
    if ((Get-FileHash -LiteralPath $path -Algorithm SHA256).Hash -ne $expected) {
        throw "SHA-256 mismatch for $path"
    }
}

function Copy-PinnedFiles($name, $url, $digest, $files) {
    $zipPath = Join-Path $cache "$name.zip"
    if (!(Test-Path -LiteralPath $zipPath)) {
        Invoke-WebRequest -Uri $url -OutFile $zipPath -MaximumRetryCount 2
    }
    Assert-FileDigest $zipPath $digest
    $archive = [IO.Compression.ZipFile]::OpenRead($zipPath)
    try {
        foreach ($entry in $files.Keys) {
            $source = $archive.GetEntry($entry)
            if (!$source) { throw "Missing $entry in $name" }
            $dest = Join-Path $stage $files[$entry]
            New-Item -ItemType Directory -Force (Split-Path $dest) | Out-Null
            [IO.Compression.ZipFileExtensions]::ExtractToFile($source, $dest)
        }
    } finally { $archive.Dispose() }
}

Copy-PinnedFiles "mpv-$($pin.version)" $pin.url $pin.sha256 @{
    'mpv.exe' = 'runtime/mpv/mpv.exe'
    'dolby/mpg-dolby.dll' = 'runtime/mpv/dolby/mpg-dolby.dll'
    'dolby/dovi.dll' = 'runtime/mpv/dolby/dovi.dll'
    'dolby/LICENSES.txt' = 'runtime/mpv/dolby/LICENSES.txt'
    'mpv.com' = 'runtime/mpv/mpv.com'
    'mpv/fonts.conf' = 'runtime/mpv/mpv/fonts.conf'
}
$vk = "VulkanRT-X64-$($pin.vulkan.version)-Components"
Copy-PinnedFiles vulkan $pin.vulkan.url $pin.vulkan.sha256 @{
    "$vk/x64/vulkan-1.dll" = 'runtime/mpv/vulkan/vulkan-1.dll'
    "$vk/VulkanRT-License.txt" = 'runtime/mpv/vulkan/LICENSE.txt'
}
Copy-PinnedFiles mediainfo $miURL $miHash @{
    'MediaInfo.exe' = 'runtime/mediainfo/MediaInfo.exe'
    'LIBCURL.DLL' = 'runtime/mediainfo/LIBCURL.DLL'
    'LICENSE' = 'runtime/mediainfo/LICENSE'
}
Assert-FileDigest "$stage/runtime/mpv/mpv.exe" $pin.exeSha256
Assert-FileDigest "$stage/runtime/mpv/vulkan/vulkan-1.dll" $pin.vulkan.dllSha256

go run ./build/tools/winres -version $version
if ($LASTEXITCODE) { throw 'Windows resource build failed' }
go build -trimpath -ldflags "-s -w -H=windowsgui -X github.com/WhiteBr1ck/MyPlayerGO/internal/buildinfo.Version=$version" -o "$stage/MyPlayerGO.exe" ./cmd/myplayergo
if ($LASTEXITCODE) { throw 'Application build failed' }
Copy-Item LICENSE, THIRD_PARTY_NOTICES.md, docs/webhook.md, examples/obsidian_webhook.py -Destination $stage
$filename = "MyPlayerGO-$version-windows-x64-portable.zip"
$asset = Join-Path $out $filename
Compress-Archive -Path "$stage/*" -DestinationPath $asset -CompressionLevel Optimal -Force
$checksum = (Get-FileHash -LiteralPath $asset -Algorithm SHA256).Hash.ToLowerInvariant()
"$checksum  $filename" | Set-Content -Encoding ascii "$out/SHA256SUMS.txt"
Write-Host "$asset ($checksum)"
