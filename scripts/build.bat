@echo off
chcp 65001 >nul
cd /d "%~dp0.."
go run ./scripts/build.go
if errorlevel 1 (
    echo.
    echo 编译失败，请查看上方错误信息。
    exit /b 1
)
