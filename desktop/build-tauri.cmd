@echo off
REM Builds the Tauri control center shell and drops it next to the Go binary.
setlocal

REM Locate a VS 2022+ C++ toolset: prefer vswhere (Community, Professional, BuildTools, ...).
set "VSWHERE=%ProgramFiles(x86)%\Microsoft Visual Studio\Installer\vswhere.exe"
if not exist "%VSWHERE%" goto :manual_vs
for /f "usebackq tokens=*" %%i in (`"%VSWHERE%" -latest -products * -requires Microsoft.VisualStudio.Component.VC.Tools.x86.x64 -property installationPath`) do set "VSINSTALL=%%i"
if defined VSINSTALL call "%VSINSTALL%\VC\Auxiliary\Build\vcvars64.bat" >nul 2>&1
if defined VCINSTALLDIR goto :built_env
:manual_vs
call "C:\Program Files\Microsoft Visual Studio\2022\Community\VC\Auxiliary\Build\vcvars64.bat" >nul 2>&1
:built_env

cd /d "%~dp0"
node prepare-ui.mjs
if errorlevel 1 exit /b 1
call npx.cmd tauri build --no-bundle
if errorlevel 1 exit /b 1

REM The Go tray looks for the shell next to its own executable.
copy /Y "src-tauri\_target\release\stand-reminder-desktop.exe" "..\stand-reminder-desktop.exe" >nul
if errorlevel 1 (
  echo Failed to copy the control center shell.
  exit /b 1
)

echo Control center shell built: ..\stand-reminder-desktop.exe
