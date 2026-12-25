package main

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// A clean Windows 10 can lack two Microsoft parts we need. They're downloaded
// only from Microsoft, and only run if Microsoft's signature on them is valid.
type part struct {
	name, url, file string
	admin           bool
	args            string
	installed       func() bool
}

var parts = []part{
	{"Visual C++ Runtime", "https://aka.ms/vs/17/release/vc_redist.x64.exe", "vc_redist.x64.exe", true, "/install /passive /norestart", hasVCRuntime},
	{"Edge WebView2 Runtime", "https://go.microsoft.com/fwlink/p/?LinkId=2124703", "MicrosoftEdgeWebview2Setup.exe", false, "/silent /install", hasWebView2},
}

func hasVCRuntime() bool {
	dir, err := windows.GetSystemDirectory()
	if err != nil {
		return false
	}
	_, err = os.Stat(filepath.Join(dir, "vcruntime140.dll"))
	return err == nil
}

func hasWebView2() bool {
	const client = `Microsoft\EdgeUpdate\Clients\{F3017226-FE2A-4295-8BDF-00C3A9A7E4C5}`
	for _, at := range []struct {
		root registry.Key
		path string
	}{{registry.LOCAL_MACHINE, `SOFTWARE\WOW6432Node\` + client}, {registry.LOCAL_MACHINE, `SOFTWARE\` + client}, {registry.CURRENT_USER, `Software\` + client}} {
		key, err := registry.OpenKey(at.root, at.path, registry.QUERY_VALUE)
		if err != nil {
			continue
		}
		v, _, err := key.GetStringValue("pv")
		key.Close()
		if err == nil && v != "" && v != "0.0.0.0" {
			return true
		}
	}
	return false
}

func missingParts() (out []part) {
	for _, p := range parts {
		if !p.installed() {
			out = append(out, p)
		}
	}
	return out
}

func (p part) install(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	dir, err := os.MkdirTemp("", "grandmas-photos-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, p.file)
	req, err := http.NewRequestWithContext(ctx, "GET", p.url, nil)
	if err != nil {
		return err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return errors.New(res.Status)
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, io.LimitReader(res.Body, 200<<20))
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	check := `$s=Get-AuthenticodeSignature -LiteralPath ` + psQuote(path) + `;if($s.Status -ne 'Valid' -or $s.SignerCertificate.Subject -notmatch '(^|, )O=Microsoft Corporation(,|$)'){exit 3}`
	if err := powershell(check); err != nil {
		return errors.New("the download was not signed by Microsoft, so it was not run")
	}
	verb := "open"
	if p.admin {
		verb = "runas"
	}
	code, err := shellRun(verb, path, p.args)
	if err != nil {
		return err
	}
	if code != 0 && code != 1638 && code != 3010 || !p.installed() {
		return fmt.Errorf("the Microsoft installer stopped with code %d", code)
	}
	return nil
}

func psQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

func powershell(script string) error {
	units := utf16.Encode([]rune("$ErrorActionPreference='Stop';" + script))
	raw := make([]byte, 0, len(units)*2)
	for _, u := range units {
		raw = append(raw, byte(u), byte(u>>8))
	}
	cmd := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-EncodedCommand", base64.StdEncoding.EncodeToString(raw))
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
	return cmd.Run()
}

// shellRun starts a program the way Explorer would, so Windows can ask for
// permission, and waits for it to finish.
func shellRun(verb, path, args string) (uint32, error) {
	v, _ := windows.UTF16PtrFromString(verb)
	f, _ := windows.UTF16PtrFromString(path)
	a, _ := windows.UTF16PtrFromString(args)
	info := struct {
		size, mask                  uint32
		window                      uintptr
		verb, file, args, directory *uint16
		show                        int32
		instance, idList            uintptr
		class                       *uint16
		classKey                    uintptr
		hotKey                      uint32
		icon                        uintptr
		process                     windows.Handle
	}{mask: 0x40 | 0x100, verb: v, file: f, args: a, show: windows.SW_SHOWNORMAL}
	info.size = uint32(unsafe.Sizeof(info))
	if ok, _, err := shell32.NewProc("ShellExecuteExW").Call(uintptr(unsafe.Pointer(&info))); ok == 0 {
		return 0, err
	}
	defer windows.CloseHandle(info.process)
	if _, err := windows.WaitForSingleObject(info.process, windows.INFINITE); err != nil {
		return 0, err
	}
	var code uint32
	err := windows.GetExitCodeProcess(info.process, &code)
	return code, err
}
