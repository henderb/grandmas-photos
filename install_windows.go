package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const uninstallKey = `Software\Microsoft\Windows\CurrentVersion\Uninstall\GrandmasPhotos`

func installedExe() string {
	base, err := windows.KnownFolderPath(windows.FOLDERID_LocalAppData, 0)
	if err != nil {
		base = os.Getenv("LOCALAPPDATA")
	}
	return filepath.Join(base, "Programs", "GrandmasPhotos", "GrandmasPhotos.exe")
}

// install needs no administrator: everything goes in this person's own folders.
func install(from string) error {
	to := installedExe()
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		return err
	}
	// Move any earlier version aside; Windows allows that even while it runs.
	for _, k := range []string{"new", "old", "bad"} {
		os.Remove(NewUpdater(to).side(k))
	}
	os.Remove(filepath.Join(filepath.Dir(to), "update.json"))
	if _, err := os.Stat(to); err == nil {
		if err := os.Rename(to, NewUpdater(to).side("old")); err != nil {
			return err
		}
	}
	if err := copyFile(from, to); err != nil {
		return err
	}
	shortcut := `$s=New-Object -ComObject WScript.Shell;foreach($d in [Environment]::GetFolderPath('Desktop'),[Environment]::GetFolderPath('Programs')){` +
		`$l=$s.CreateShortcut((Join-Path $d 'Grandmas Photos.lnk'));$l.TargetPath=` + psQuote(to) + `;$l.WorkingDirectory=` + psQuote(filepath.Dir(to)) + `;$l.Description='See and find your photos';$l.Save()}`
	if err := powershell(shortcut); err != nil {
		return fmt.Errorf("make the desktop icon: %w", err)
	}
	key, _, err := registry.CreateKey(registry.CURRENT_USER, uninstallKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer key.Close()
	for k, v := range map[string]string{"DisplayName": "Grandma's Photos", "DisplayIcon": to, "InstallLocation": filepath.Dir(to), "UninstallString": `"` + to + `" --uninstall`} {
		if err := key.SetStringValue(k, v); err != nil {
			return err
		}
	}
	key.SetDWordValue("NoModify", 1)
	key.SetDWordValue("NoRepair", 1)
	return nil
}

func uninstall() error {
	powershell(`foreach($d in [Environment]::GetFolderPath('Desktop'),[Environment]::GetFolderPath('Programs')){Remove-Item (Join-Path $d 'Grandmas Photos.lnk') -Force -ErrorAction SilentlyContinue}`)
	registry.DeleteKey(registry.CURRENT_USER, uninstallKey)
	// This program can't delete itself while running, so leave that to cmd.
	dir := filepath.Dir(installedExe())
	cmd := exec.Command("cmd.exe")
	cmd.Dir = os.TempDir()
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000, CmdLine: `cmd.exe /d /c ping -n 4 127.0.0.1 >nul & rd /s /q "` + dir + `"`}
	return cmd.Start()
}
