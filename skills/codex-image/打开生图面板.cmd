@echo off
setlocal
set "IMAGE_ARCH=amd64"
if /I "%PROCESSOR_ARCHITECTURE%"=="ARM64" set "IMAGE_ARCH=arm64"
if /I "%PROCESSOR_ARCHITEW6432%"=="ARM64" set "IMAGE_ARCH=arm64"
"%~dp0bin\codex-image-windows-%IMAGE_ARCH%.exe" panel --out-dir "%USERPROFILE%\Pictures\Codex Image"
if errorlevel 1 pause
