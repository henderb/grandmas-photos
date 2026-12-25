package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
	"unsafe"

	webview2 "github.com/jchv/go-webview2"
	"golang.org/x/sys/windows"
)

const windowTitle = "Grandma’s Photos"

const idOK, idYes = 1, 6 // what MessageBox answers

var user32 = windows.NewLazySystemDLL("user32.dll")

func init() { runtime.LockOSThread() } // the window lives on the main thread

func say(text string, flags uint32) int32 {
	t, _ := windows.UTF16PtrFromString(text)
	c, _ := windows.UTF16PtrFromString(windowTitle)
	r, _ := windows.MessageBox(0, t, c, flags|windows.MB_SETFOREGROUND)
	return r
}

func main() {
	dir := dataDir()
	openLog(dir)
	defer func() {
		if r := recover(); r != nil {
			log.Printf("panic: %v", r)
			panic(r)
		}
	}()
	self, err := os.Executable()
	if err != nil {
		log.Fatal(err)
	}
	home := installedExe()
	switch {
	case slices.Contains(os.Args[1:], "--uninstall"):
		if say("Remove Grandma’s Photos from this computer?\n\nYour photos and memory sticks are not touched. The names you gave your sticks are kept, in case you put it back.", windows.MB_YESNO|windows.MB_ICONQUESTION|windows.MB_DEFBUTTON2) == idYes {
			if err := uninstall(); err != nil {
				log.Printf("uninstall: %v", err)
			}
		}
		return
	case !strings.EqualFold(self, home) && os.Getenv("PHOTOS_PORTABLE") == "":
		quiet := slices.Contains(os.Args[1:], "--install")
		if !quiet && say("Put Grandma’s Photos on this computer?\n\nIt will add an icon to the desktop.", windows.MB_YESNO|windows.MB_ICONQUESTION) != idYes {
			return
		}
		if !getParts() {
			return
		}
		if err := install(self); err != nil {
			log.Printf("install: %v", err)
			say("It couldn’t be installed:\n\n"+err.Error()+"\n\nIf Grandma’s Photos is open, close it and try again.", windows.MB_ICONERROR)
			return
		}
		start(home)
		return
	}

	// One window only. A second double-click brings back the first.
	name, _ := windows.UTF16PtrFromString(`Local\GrandmasPhotos`)
	mutex, err := windows.CreateMutex(nil, false, name)
	for i := 0; err == windows.ERROR_ALREADY_EXISTS && i < 40; i++ {
		if mutex != 0 {
			windows.CloseHandle(mutex)
		}
		if showExisting() {
			return
		}
		time.Sleep(250 * time.Millisecond) // it may be closing, or restarting after an update
		mutex, err = windows.CreateMutex(nil, false, name)
	}
	if err != nil {
		return
	}

	updater := NewUpdater(self)
	log.Printf("starting version %s", version)
	if updater.Starting() {
		windows.CloseHandle(mutex)
		start(self)
		return
	}
	if !getParts() {
		return
	}
	restart, err := run(dir, updater)
	if err != nil {
		log.Printf("could not start: %v", err)
		windows.CloseHandle(mutex)
		say("Grandma’s Photos couldn’t open. Please try again.\n\nIf it keeps happening, the details are in\n"+filepath.Join(dir, "log.txt"), windows.MB_ICONERROR)
		os.Exit(1)
	}
	if updater.Closing() {
		log.Print("the update will be used next time")
	}
	windows.CloseHandle(mutex)
	if restart {
		start(self)
	}
}

func run(dir string, updater *Updater) (restart bool, err error) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	url, stop, err := serve(ctx, dir, "127.0.0.1:0")
	if err != nil {
		// A half-unpacked database engine is the one thing worth a second try.
		log.Printf("first try: %v", err)
		os.Remove(filepath.Join(dir, "engine", "ok"))
		return false, err
	}
	markEngine(dir)
	defer stop()
	// Pictures come from this computer anyway, so the window needn't hoard copies.
	os.Setenv("WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS", "--disk-cache-size=52428800")
	w := webview2.NewWithOptions(webview2.WebViewOptions{
		DataPath: filepath.Join(dir, "browser"), AutoFocus: true,
		WindowOptions: webview2.WindowOptions{Title: windowTitle, Width: 1200, Height: 800, Center: true, IconId: 1},
	})
	if w == nil {
		return false, fmt.Errorf("the window could not be made")
	}
	defer w.Destroy()
	w.SetSize(800, 560, webview2.HintMin)
	hwnd := uintptr(w.Window())
	user32.NewProc("ShowWindow").Call(hwnd, windows.SW_SHOWMAXIMIZED)
	toFront(hwnd)
	w.Navigate(url)

	go updater.Run(ctx)
	go func() {
		// The page asks for its status as soon as it has drawn. If it's still
		// doing so after a while, this version works.
		for ctx.Err() == nil && lastSeen.Load() == 0 {
			time.Sleep(time.Second)
		}
		time.Sleep(20 * time.Second)
		if ctx.Err() == nil {
			updater.Healthy()
		}
		// Someone who never closes it still gets updates, when nobody is there.
		for ctx.Err() == nil {
			time.Sleep(time.Minute)
			if updater.Ready() != 0 && idleFor() > 30*time.Minute {
				restart = true
				w.Dispatch(w.Terminate)
				return
			}
		}
	}()
	w.Run()
	log.Print("window closed")
	return restart, nil
}

// getParts makes sure Microsoft's pieces are there, asking first.
func getParts() bool {
	missing := missingParts()
	if len(missing) == 0 {
		return true
	}
	if say("Windows needs a free part from Microsoft first. I’ll download it now, which takes a minute or two.\n\nIf Windows asks for permission, choose Yes.", windows.MB_OKCANCEL|windows.MB_ICONINFORMATION) != idOK {
		return false
	}
	for _, p := range missing {
		if err := p.install(context.Background()); err != nil {
			log.Printf("%s: %v", p.name, err)
			say("The Microsoft "+p.name+" couldn’t be installed:\n\n"+err.Error()+"\n\nCheck the internet connection and try again.", windows.MB_ICONERROR)
			return false
		}
	}
	return true
}

func start(exe string) {
	cmd := exec.Command(exe)
	cmd.Dir = filepath.Dir(exe)
	if err := cmd.Start(); err != nil {
		log.Printf("start: %v", err)
	}
}

func showExisting() bool {
	class, _ := windows.UTF16PtrFromString("webview")
	title, _ := windows.UTF16PtrFromString(windowTitle)
	hwnd, _, _ := user32.NewProc("FindWindowW").Call(uintptr(unsafe.Pointer(class)), uintptr(unsafe.Pointer(title)))
	if hwnd == 0 {
		return false
	}
	if small, _, _ := user32.NewProc("IsIconic").Call(hwnd); small != 0 {
		user32.NewProc("ShowWindow").Call(hwnd, windows.SW_RESTORE)
	}
	toFront(hwnd)
	return true
}

// toFront makes ours the active window, so she can type straight away. Windows
// refuses this to a program it thinks started in the background, unless we
// share input with whichever window is in front for a moment.
func toFront(hwnd uintptr) {
	set := user32.NewProc("SetForegroundWindow")
	set.Call(hwnd)
	front, _, _ := user32.NewProc("GetForegroundWindow").Call()
	if front == hwnd || front == 0 {
		return
	}
	other, _, _ := user32.NewProc("GetWindowThreadProcessId").Call(front, 0)
	self := uintptr(windows.GetCurrentThreadId())
	attach := user32.NewProc("AttachThreadInput")
	if ok, _, _ := attach.Call(self, other, 1); ok != 0 {
		user32.NewProc("BringWindowToTop").Call(hwnd)
		set.Call(hwnd)
		attach.Call(self, other, 0)
	}
}

// idleFor is how long since anyone touched the mouse or keyboard.
func idleFor() time.Duration {
	info := struct{ size, tick uint32 }{size: 8}
	if ok, _, _ := user32.NewProc("GetLastInputInfo").Call(uintptr(unsafe.Pointer(&info))); ok == 0 {
		return 0
	}
	tick, _, _ := windows.NewLazySystemDLL("kernel32.dll").NewProc("GetTickCount").Call()
	return time.Duration(uint32(tick)-info.tick) * time.Millisecond
}
