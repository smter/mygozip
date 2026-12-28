; MyGoZip Windows installer include: uninstall cleanup hook MATERIAL ONLY.
;
; Wiring this file into mygo.config.ts (windows.installerInclude) is owned by
; the release/config owner and is NOT done by the native shell task. This file
; only defines customUnInstallBefore, which MyGo runs at the start of the
; uninstaller after the app is closed and before the uninstaller deletes its
; shortcuts/registry entries/app files, so the installed app can remove the
; system integration it owns (legacy CLSID/ProgIDs, policy value, owned sparse
; package) using its fixed --mygozip-uninstall-integration mode.
;
; Rules:
;  - fixed command line, no user input, no shell/cmd.exe, no password;
;  - only the app's own cleanup code removes entries; this script never deletes
;    user default applications, UserChoice, other apps' OpenWithProgids, or
;    user data;
;  - a non-zero exit is reported/warned, never silently treated as success;
;  - silent uninstalls (/S) must not block on a message box (/SD IDOK).
;
; NSIS is not installed on the current development host, so this include has
; been statically checked only (scripts/check-installer-nsh.mjs); it has not
; been compiled or run inside a real installer/uninstaller.
!ifndef MYGOZIP_INSTALLER_NSH
!define MYGOZIP_INSTALLER_NSH

!macro customUnInstallBefore
  DetailPrint "MyGoZip: removing MyGoZip-owned system integration before uninstall..."
  nsExec::ExecToStack '"$INSTDIR\MyGoZip.exe" --mygozip-uninstall-integration'
  Pop $0
  Pop $1
  StrCmp $0 "0" mygozip_integration_cleanup_ok
    DetailPrint "MyGoZip: system integration cleanup failed (exit code $0). MyGoZip-owned entries may remain; use Settings > System integration after reinstalling to remove them."
    MessageBox MB_OK|MB_ICONEXCLAMATION|MB_SETFOREGROUND "MyGoZip could not fully remove its own system integration entries. Some MyGoZip-owned items may remain. Reinstall MyGoZip and use Settings > System integration to remove them." /SD IDOK
  mygozip_integration_cleanup_ok:
!macroend

!endif ; MYGOZIP_INSTALLER_NSH
