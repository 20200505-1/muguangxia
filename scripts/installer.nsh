; Keep this list in sync with the files bundled in the Windows installer.
; 覆盖安装旧版时清掉旧程序文件名与旧快捷方式，安装目录、注册表标识保持不变，
; 所以新安装包会直接覆盖到原来的位置，不会多出一套安装。
!macro customInstall
  Delete "$INSTDIR\Zhangping.exe"
  Delete "$DESKTOP\掌屏.lnk"
  Delete "$SMPROGRAMS\掌屏.lnk"
  Delete "$DESKTOP\幕汐.lnk"
  Delete "$SMPROGRAMS\幕汐.lnk"
!macroend

!macro customUnInstall
  SetOutPath "$TEMP"
  Delete "$INSTDIR\幕光匣.exe"
  Delete "$INSTDIR\Zhangping.exe"
  Delete "$INSTDIR\mpv-2.dll"
  Delete "$INSTDIR\THIRD_PARTY_NOTICES.txt"
  Delete "$INSTDIR\icon.png"
  Delete "$INSTDIR\.mygo-files"
  Delete "$INSTDIR\Uninstall.exe"
  Delete "$DESKTOP\掌屏.lnk"
  Delete "$SMPROGRAMS\掌屏.lnk"
  RMDir "$INSTDIR"

  ; MyGo has already removed the shortcuts and registry entries. Leave the
  ; uninstall section before its default recursive directory removal.
  Return
!macroend
