@echo off
setlocal EnableDelayedExpansion
title AI-Remote Windows Installer

echo ========================================================
echo   AI-Remote Unified (Host + Controller) Setup Wizard
echo ========================================================

set "INSTALL_DIR=%LOCALAPPDATA%\Programs\AI-Remote"
echo [1/4] Creating installation folder: "%INSTALL_DIR%"
if not exist "%INSTALL_DIR%" mkdir "%INSTALL_DIR%"

echo [2/4] Copying AI-Remote executable...
copy /Y "%~dp0ai-remote.exe" "%INSTALL_DIR%\ai-remote.exe" >nul
if errorlevel 1 (
    echo [ERROR] Failed to copy ai-remote.exe. Make sure ai-remote.exe is in the same folder.
    pause
    exit /b 1
)

echo [3/4] Creating Desktop and Start Menu shortcuts...
powershell -NoProfile -ExecutionPolicy Bypass -Command ^
  "$ws = New-Object -ComObject WScript.Shell; " ^
  "$desk = [Environment]::GetFolderPath('Desktop'); " ^
  "$s1 = $ws.CreateShortcut((Join-Path $desk 'AI-Remote.lnk')); " ^
  "$s1.TargetPath = '%INSTALL_DIR%\ai-remote.exe'; " ^
  "$s1.WorkingDirectory = '%INSTALL_DIR%'; " ^
  "$s1.Description = 'AI-Remote Unified Host and Controller'; " ^
  "$s1.Save(); " ^
  "$sm = [Environment]::GetFolderPath('Programs'); " ^
  "$s2 = $ws.CreateShortcut((Join-Path $sm 'AI-Remote.lnk')); " ^
  "$s2.TargetPath = '%INSTALL_DIR%\ai-remote.exe'; " ^
  "$s2.WorkingDirectory = '%INSTALL_DIR%'; " ^
  "$s2.Save();"

echo [4/4] Adding Windows Firewall LAN discovery rule (if running as Admin)...
netsh advfirewall firewall add rule name="AI-Remote LAN" dir=in action=allow program="%INSTALL_DIR%\ai-remote.exe" enable=yes >nul 2>&1

echo.
echo Installation Complete! Launching AI-Remote...
start "" "%INSTALL_DIR%\ai-remote.exe"
echo Done.
pause
