#!/bin/sh
# Builds Sallyport.exe into $1 (default dist/). Run from the repo root.
# A clients/windows/rsrc_windows_amd64.syso, if present (CI makes one from
# icons/app.ico), gives the .exe its icon.
set -eu
out=${1:-dist}
mkdir -p "$out"
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -trimpath \
	-ldflags "-H windowsgui -s -w -X main.version=${VERSION:-dev}" -o "$out/Sallyport.exe" ./clients/windows
