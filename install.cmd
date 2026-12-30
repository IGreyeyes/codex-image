@echo off
setlocal EnableExtensions DisableDelayedExpansion
chcp 65001 >nul
set "SOURCE=%~dp0skills\codex-image"
if not defined CODEX_HOME set "CODEX_HOME=%USERPROFILE%\.codex"
set "DEST=%CODEX_HOME%\skills\codex-image"
set "ARCH=amd64"
if /I "%PROCESSOR_ARCHITECTURE%"=="ARM64" set "ARCH=arm64"
if /I "%PROCESSOR_ARCHITEW6432%"=="ARM64" set "ARCH=arm64"
if not exist "%SOURCE%\SKILL.md" goto missing
if not exist "%SOURCE%\bin\codex-image-windows-%ARCH%.exe" goto missing
if exist "%DEST%" goto exists
if exist "%USERPROFILE%\.agents\skills\codex-image\SKILL.md" goto exists
robocopy "%SOURCE%" "%DEST%" /E /XJ /R:1 /W:1 /NFL /NDL /NJH /NJS /NP
if errorlevel 8 goto failed
echo [Codex Image] 已安装到 "%DEST%"
echo 请在 Codex 新对话输入 $codex-image 配置图片服务。
echo 只在本机配置页输入自己的 API 密钥，无需发给任何人。
if /I not "%~1"=="--quiet" pause
exit /b 0

:missing
echo 请先完整解压 ZIP，再从解压后的目录运行 install.cmd。
goto stop
:exists
echo 已有同名技能或目录，本次没有覆盖。升级方法见 README.md。
goto stop
:failed
echo 复制未完成，请检查安装目录和写入权限。
:stop
if /I not "%~1"=="--quiet" pause
exit /b 1
