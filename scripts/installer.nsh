; Keep this list in sync with the files bundled in the Windows installer.
; 覆盖安装旧版时清掉旧程序文件名、旧快捷方式与旧的 zhangping 应用标识，
; 安装目录沿用旧卸载项里记录的位置，所以新安装包会直接覆盖到原来的位置，
; 不会多出一套安装。

; 0.1.3.1 及更早版本的应用标识是 com.zhangping.desktop，卸载项和文件关联
; 都挂在旧名字下。新安装包改为 com.muguangxia.desktop；安装前先沿用旧卸载
; 项里的安装目录，安装完再把旧卸载项和旧 ProgID 清掉。
!macro customInit
  ReadRegStr $0 HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\com.muguangxia.desktop" "InstallLocation"
  StrCmp $0 "" 0 mu_init_done
  ReadRegStr $0 HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\com.zhangping.desktop" "InstallLocation"
  StrCmp $0 "" mu_init_done
  StrCpy $INSTDIR $0
  mu_init_done:
!macroend

; 删掉旧标识留下的文件类型关联；如果用户已经把旧 ProgID 选为默认打开方式
; （UserChoice 带哈希，改不了），就保留它，避免默认打开方式失效。
Function muCleanLegacyFileAssociation
  Exch $0 ; 扩展名，不带点
  Push $1
  Push $2
  StrCpy $2 "com.zhangping.desktop.$0"
  ReadRegStr $1 HKCU "Software\Microsoft\Windows\CurrentVersion\Explorer\FileExts\.$0\UserChoice" "ProgId"
  StrCmp $1 $2 mu_clean_done
  DeleteRegKey HKCU "Software\Classes\$2"
  DeleteRegValue HKCU "Software\Classes\.$0\OpenWithProgids" "$2"
  mu_clean_done:
  Pop $2
  Pop $1
  Pop $0
FunctionEnd

!macro customInstall
  Delete "$INSTDIR\Zhangping.exe"
  Delete "$DESKTOP\掌屏.lnk"
  Delete "$SMPROGRAMS\掌屏.lnk"
  Delete "$DESKTOP\幕汐.lnk"
  Delete "$SMPROGRAMS\幕汐.lnk"
  DeleteRegKey HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\com.zhangping.desktop"
  Push mp4
  Call muCleanLegacyFileAssociation
  Push m4v
  Call muCleanLegacyFileAssociation
  Push mov
  Call muCleanLegacyFileAssociation
  Push m3u8
  Call muCleanLegacyFileAssociation
  Push mkv
  Call muCleanLegacyFileAssociation
  Push webm
  Call muCleanLegacyFileAssociation
  Push flv
  Call muCleanLegacyFileAssociation
  Push ts
  Call muCleanLegacyFileAssociation
  Push m2ts
  Call muCleanLegacyFileAssociation
  Push avi
  Call muCleanLegacyFileAssociation
  Push wmv
  Call muCleanLegacyFileAssociation
  Push mpg
  Call muCleanLegacyFileAssociation
  Push mpeg
  Call muCleanLegacyFileAssociation
  Push rmvb
  Call muCleanLegacyFileAssociation
  Push 3gp
  Call muCleanLegacyFileAssociation
  Push ogv
  Call muCleanLegacyFileAssociation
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
  DeleteRegKey HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\com.zhangping.desktop"
  RMDir "$INSTDIR"

  ; MyGo has already removed the shortcuts and registry entries. Leave the
  ; uninstall section before its default recursive directory removal.
  Return
!macroend
