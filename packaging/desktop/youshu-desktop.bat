@echo off
rem 邮枢 YouShu 桌面最小壳（Windows）：本地运行 server 并打开浏览器。
rem 把本文件与 youshu-server-windows-amd64.exe 放在同一目录，双击运行。
rem 数据目录默认 %APPDATA%\YouShu，可用 YOUSHU_DATA_DIR 覆盖；端口 YOUSHU_PORT（默认 18787）。
setlocal
set "BIN=%~dp0youshu-server-windows-amd64.exe"
if not exist "%BIN%" set "BIN=%~dp0youshu-server.exe"
if not exist "%BIN%" (
  echo 未找到 youshu-server-windows-amd64.exe，请与本文件放在同一目录。
  pause
  exit /b 1
)
if "%YOUSHU_DATA_DIR%"=="" set "YOUSHU_DATA_DIR=%APPDATA%\YouShu"
if "%YOUSHU_PORT%"=="" set "YOUSHU_PORT=18787"
if not exist "%YOUSHU_DATA_DIR%" mkdir "%YOUSHU_DATA_DIR%"
set "YOUSHU_LISTEN=127.0.0.1:%YOUSHU_PORT%"
echo 邮枢数据目录：%YOUSHU_DATA_DIR%
echo 界面地址：http://127.0.0.1:%YOUSHU_PORT%/ （关闭本窗口即停止）
start "" "http://127.0.0.1:%YOUSHU_PORT%/"
"%BIN%"
endlocal
