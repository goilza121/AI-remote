@echo off
setlocal
title AI-Remote Uninstaller
set "INSTALL_DIR=%LOCALAPPDATA%\Programs\AI-Remote"
taskkill /F /IM ai-remote.exe >nul 2>&1
del /F /Q "%USERPROFILE%\Desktop\AI-Remote.lnk" >nul 2>&1
del /F /Q "%APPDATA%\Microsoft\Windows\Start Menu\Programs\AI-Remote.lnk" >nul 2>&1
if exist "%INSTALL_DIR%" rmdir /S /Q "%INSTALL_DIR%"
echo AI-Remote has been uninstalled.
pause
