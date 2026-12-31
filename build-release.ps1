# Run from PowerShell. The version and notes live in skills/codex-image/src.
param([string]$Go = 'go')
$ErrorActionPreference='Stop'
$Go=(Get-Command -Name $Go -CommandType Application -ErrorAction Stop | Select-Object -First 1).Source
$repo=$PSScriptRoot
$skill=Join-Path $repo 'skills/codex-image'
$utf8=New-Object System.Text.UTF8Encoding($false)
$version=[IO.File]::ReadAllText("$skill/src/version.txt").Trim()
if($version -notmatch '^(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})(-beta\.[1-9][0-9]*)?$'){throw 'Use a version such as 1.2.0 or 1.2.0-beta.1'}
if(-not [IO.File]::ReadAllText("$skill/src/changes.md").Trim()){throw 'Missing release notes'}
$oldOs=$env:GOOS
$oldArch=$env:GOARCH
$oldCgo=$env:CGO_ENABLED
Push-Location "$skill/src"
try{
    $env:CGO_ENABLED='0'
    $env:GOOS=$null
    $env:GOARCH=$null
    & $Go test -count=1 ./...
    if($LASTEXITCODE){throw 'Go tests failed'}
    & $Go vet ./...
    if($LASTEXITCODE){throw 'Go vet failed'}
    $sums=foreach($target in 'darwin-amd64','darwin-arm64','windows-amd64','windows-arm64'){
        $env:GOOS,$env:GOARCH=$target.Split('-')
        $name="codex-image-$target"
        if($env:GOOS -eq 'windows'){$name+='.exe'}
        & $Go build -trimpath -buildvcs=false -ldflags '-s -w -buildid=' -o "$skill/bin/$name" .
        if($LASTEXITCODE){throw "Build failed for $target"}
        (Get-FileHash -LiteralPath "$skill/bin/$name" -Algorithm SHA256).Hash.ToLowerInvariant()+"  skills/codex-image/bin/$name"
    }
}finally{
    Pop-Location
    $env:GOOS=$oldOs
    $env:GOARCH=$oldArch
    $env:CGO_ENABLED=$oldCgo
}
[IO.File]::WriteAllText("$repo/SHA256SUMS",($sums -join [char]10)+[char]10,$utf8)
# Match the distribution allowlist. No API settings, local templates or backups.
$files=[ordered]@{}
foreach($file in Get-ChildItem -LiteralPath $skill -Recurse -File | Sort-Object FullName){
    $key=$file.FullName.Substring($skill.Length+1).Replace('\','/')
    if($key -eq 'manifest.json'){continue}
    if($key -notmatch '^(SKILL\.md|LICENSE-[^/]+|[^/]+\.(cmd|command)|agents/openai\.yaml|references/[^/]+\.md|src/([^/]+\.go|go\.mod|panel\.html|reverse\.html|reverse\.txt|configure\.html|preferences\.html|update\.html|version\.txt|changes\.md)|bin/codex-image-(darwin-(arm64|amd64)|windows-(arm64|amd64)\.exe))$'){
        throw "Unexpected file inside release source: $key"
    }
    $files[$key]=(Get-FileHash -LiteralPath $file.FullName -Algorithm SHA256).Hash.ToLowerInvariant()
}
$manifest=($files | ConvertTo-Json).Replace([Environment]::NewLine,[string][char]10)+[char]10
[IO.File]::WriteAllText("$skill/manifest.json",$manifest,$utf8)
$dist=Join-Path $repo 'dist'
$null=New-Item -ItemType Directory -Path $dist -Force
$package=Join-Path $dist "codex-image-v$version.zip"
$temp=$package+'.part-'+[guid]::NewGuid().ToString('N')
Add-Type -AssemblyName System.IO.Compression
Add-Type -AssemblyName System.IO.Compression.FileSystem
$zip=[IO.Compression.ZipFile]::Open($temp,[IO.Compression.ZipArchiveMode]::Create,$utf8)
try{
    $paths=@('README.md','SHA256SUMS','install.cmd','install.command','docs/panel.png','docs/reverse.png','skills/codex-image/manifest.json')
    $paths+=@('docs/使用指南.md','docs/发布流程.md')
    if($version -match '-beta\.'){$paths+=@('账号试用说明.txt')}
    $paths+=@($files.Keys | ForEach-Object { "skills/codex-image/$_" })
    foreach($path in $paths){
        $entry=[IO.Compression.ZipFileExtensions]::CreateEntryFromFile($zip,"$repo/$path",$path,[IO.Compression.CompressionLevel]::Optimal)
        if($path -match '\.command$|/bin/codex-image-darwin-'){$entry.ExternalAttributes=493 -shl 16}
    }
}finally{$zip.Dispose()}
$check=[IO.Compression.ZipFile]::OpenRead($temp)
try{
    if($check.Entries.Count -ne $paths.Count){throw 'Incorrect ZIP entry count'}
    foreach($entry in $check.Entries){
        $reader=$entry.Open()
        try{$hash=(Get-FileHash -InputStream $reader -Algorithm SHA256).Hash}finally{$reader.Dispose()}
        if($hash -ne (Get-FileHash -LiteralPath "$repo/$($entry.FullName)" -Algorithm SHA256).Hash){throw "ZIP check failed: $($entry.FullName)"}
    }
}finally{$check.Dispose()}
Move-Item -LiteralPath $temp -Destination $package -Force
Write-Output "Release tag: v$version"
Write-Output "Upload: $package"
Write-Output "SHA-256: $((Get-FileHash -LiteralPath $package -Algorithm SHA256).Hash.ToLowerInvariant())"
