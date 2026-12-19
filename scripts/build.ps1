$ErrorActionPreference = "Stop"

Write-Host "==> Generating Templ views..."
templ generate

if (Get-Command tailwindcss -ErrorAction SilentlyContinue) {
    Write-Host "==> Building Tailwind CSS (minified)..."
    tailwindcss -i static/css/input.css -o static/css/app.css --minify
} else {
    Write-Host "==> tailwindcss CLI not found in PATH; keeping existing static/css/app.css"
}

Write-Host "==> Building DevManuals binary (CGO_ENABLED=0)..."
New-Item -ItemType Directory -Force -Path bin | Out-Null
$env:CGO_ENABLED = "0"
go build -trimpath -ldflags="-s -w" -o bin\devmanuals.exe ./cmd/server

Write-Host "==> Build complete: bin\devmanuals.exe"
