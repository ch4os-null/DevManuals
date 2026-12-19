#!/usr/bin/env bash
set -euo pipefail

echo "==> Generating Templ views..."
templ generate

if command -v tailwindcss >/dev/null 2>&1; then
  echo "==> Building Tailwind CSS (minified)..."
  tailwindcss -i static/css/input.css -o static/css/app.css --minify
else
  echo "==> tailwindcss CLI not found in PATH; keeping existing static/css/app.css"
fi

echo "==> Building Linux amd64 static binary (CGO_ENABLED=0)..."
mkdir -p bin
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o bin/devmanuals ./cmd/server

echo "==> Build complete: bin/devmanuals"
