param(
    [string]$Version = "dev",
    # Where the assets are written. Defaults to dist/ at the repo root.
    [string]$OutputDir = "",
    # Also write the cosign .sig/.pem files the release workflow publishes.
    # Needs cosign on PATH; keyless signing opens a browser to log in.
    [switch]$Sign
)

$ErrorActionPreference = "Stop"

$root = Split-Path -Parent $PSScriptRoot
if ($OutputDir) {
    $dist = $ExecutionContext.SessionState.Path.GetUnresolvedProviderPathFromPSPath($OutputDir)
} else {
    $dist = Join-Path $root "dist"
}

# Keep in sync with the build matrix in .github/workflows/release.yml and
# the platform/arch maps in scripts/install.js: every platform the npm
# installer accepts must have an asset and a .sha256 next to it.
$targets = @(
    @{ GOOS = "linux";   GOARCH = "amd64"; Output = "agit-linux-amd64" },
    @{ GOOS = "linux";   GOARCH = "arm64"; Output = "agit-linux-arm64" },
    @{ GOOS = "darwin";  GOARCH = "amd64"; Output = "agit-darwin-amd64" },
    @{ GOOS = "darwin";  GOARCH = "arm64"; Output = "agit-darwin-arm64" },
    @{ GOOS = "windows"; GOARCH = "amd64"; Output = "agit-windows-amd64.exe" },
    @{ GOOS = "windows"; GOARCH = "arm64"; Output = "agit-windows-arm64.exe" }
)

if ($Sign -and -not (Get-Command cosign -ErrorAction SilentlyContinue)) {
    throw "-Sign needs cosign on PATH"
}

New-Item -ItemType Directory -Force -Path $dist | Out-Null
Remove-Item -Force -ErrorAction SilentlyContinue (Join-Path $dist "agit-*")

Push-Location $root
try {
    foreach ($target in $targets) {
        $env:GOOS = $target.GOOS
        $env:GOARCH = $target.GOARCH
        $env:CGO_ENABLED = "0"

        $output = Join-Path $dist $target.Output
        go build -trimpath -ldflags "-s -w -X main.version=$Version" -o $output ./cmd/agit
        if ($LASTEXITCODE -ne 0) {
            throw "go build failed for $($target.Output)"
        }

        # Same line as `sha256sum <asset>` in the workflow: hash, two spaces,
        # asset name, LF.
        $hash = (Get-FileHash -Algorithm SHA256 $output).Hash.ToLower()
        [System.IO.File]::WriteAllText("$output.sha256", "$hash  $($target.Output)`n")

        if ($Sign) {
            cosign sign-blob --yes --output-signature "$output.sig" --output-certificate "$output.pem" $output
            if ($LASTEXITCODE -ne 0) {
                throw "cosign sign-blob failed for $($target.Output)"
            }
        }
    }
} finally {
    Pop-Location
    Remove-Item Env:\GOOS -ErrorAction SilentlyContinue
    Remove-Item Env:\GOARCH -ErrorAction SilentlyContinue
    Remove-Item Env:\CGO_ENABLED -ErrorAction SilentlyContinue
}

if (-not $Sign) {
    Write-Host "Skipped cosign .sig/.pem files; pass -Sign to match the release workflow's asset set"
}
Write-Host "Built release assets in $dist"
