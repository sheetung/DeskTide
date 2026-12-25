; Inno Setup script for DeskTide
; Uses Inno Setup 6.x

#define MyAppName "DeskTide"
#ifndef MyAppVersion
  #define MyAppVersion "0.8.0"
#endif
#define MyAppPublisher "sheetung"
#define MyAppURL "https://github.com/sheetung/DeskTide"
#define MyAppExeName "desktide.exe"

[Setup]
AppId={{B8F4A3D2-1C5E-4F7A-9B6D-3E2F1C8A0D5B}
AppName={#MyAppName}
AppVersion={#MyAppVersion}
AppPublisher={#MyAppPublisher}
AppPublisherURL={#MyAppURL}
AppSupportURL={#MyAppURL}
AppUpdatesURL={#MyAppURL}
DefaultDirName={autopf}\{#MyAppName}
DefaultGroupName={#MyAppName}
AllowNoIcons=yes
OutputDir=dist
OutputBaseFilename=DeskTide-{#MyAppVersion}-Setup
Compression=lzma2
SolidCompression=yes
WizardStyle=modern
PrivilegesRequired=lowest
UninstallDisplayIcon={app}\{#MyAppExeName}
ArchitecturesInstallIn64BitMode=x64compatible

[Tasks]
Name: "desktopicon"; Description: "Create a &desktop shortcut"; GroupDescription: "Additional shortcuts:"
Name: "startup"; Description: "&Launch at Windows startup"; GroupDescription: "Additional options:"

[Files]
Source: "desktide.exe"; DestDir: "{app}"; Flags: ignoreversion
Source: "desktide-desktop.exe"; DestDir: "{app}"; Flags: ignoreversion
Source: "assets\desktide_black.ico"; DestDir: "{app}"; Flags: ignoreversion

[Icons]
Name: "{group}\{#MyAppName}"; Filename: "{app}\{#MyAppExeName}"; AppUserModelID: "DeskTide.App"; IconFilename: "{app}\desktide_black.ico"
Name: "{group}\{cm:UninstallProgram,{#MyAppName}}"; Filename: "{uninstallexe}"; IconFilename: "{app}\desktide_black.ico"
Name: "{autodesktop}\{#MyAppName}"; Filename: "{app}\{#MyAppExeName}"; Tasks: desktopicon; AppUserModelID: "DeskTide.App"; IconFilename: "{app}\desktide_black.ico"

[Registry]
; Add to Windows startup
Root: HKCU; Subkey: "Software\Microsoft\Windows\CurrentVersion\Run"; ValueType: string; ValueName: "DeskTide"; ValueData: """{app}\{#MyAppExeName}"""; Tasks: startup; Flags: uninsdeletevalue

[Run]
Filename: "{app}\{#MyAppExeName}"; Description: "{cm:LaunchProgram,{#MyAppName}}"; Flags: nowait postinstall skipifsilent

[UninstallRun]
Filename: "taskkill"; Parameters: "/f /im desktide.exe"; Flags: runhidden; RunOnceId: "KillTray"
Filename: "taskkill"; Parameters: "/f /im desktide-desktop.exe"; Flags: runhidden; RunOnceId: "KillShell"
