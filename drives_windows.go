package main

import (
	"errors"
	"fmt"
	"image"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

func init() {
	// Never let Windows pop up "There is no disk in the drive".
	windows.SetErrorMode(windows.SEM_FAILCRITICALERRORS | windows.SEM_NOOPENFILEERRORBOX)
}

func listDrives() ([]Drive, error) {
	mask, err := windows.GetLogicalDrives()
	if err != nil {
		return nil, err
	}
	system := strings.ToUpper(os.Getenv("SystemDrive"))
	var out []Drive
	for i := 2; i < 26; i++ { // skip A: and B:
		letter := string(rune('A'+i)) + ":"
		if mask&(1<<i) == 0 || letter == system {
			continue
		}
		root, _ := windows.UTF16PtrFromString(letter + `\`)
		switch windows.GetDriveType(root) {
		case windows.DRIVE_REMOVABLE:
		case windows.DRIVE_FIXED: // USB hard disks call themselves fixed
			if !onUSB(letter) {
				continue
			}
		default:
			continue
		}
		var label [windows.MAX_PATH + 1]uint16
		var serial uint32
		if windows.GetVolumeInformation(root, &label[0], uint32(len(label)), &serial, nil, nil, nil, 0) != nil {
			continue // an empty card reader
		}
		var size uint64
		if windows.GetDiskFreeSpaceEx(root, nil, &size, nil) != nil {
			continue
		}
		out = append(out, Drive{
			Root: letter + `\`, Size: int64(size),
			Key:   fmt.Sprintf("%08x-%d", serial, size),
			Label: windows.UTF16ToString(label[:]),
		})
	}
	return out, nil
}

func onUSB(letter string) bool {
	name, _ := windows.UTF16PtrFromString(`\\.\` + letter)
	h, err := windows.CreateFile(name, 0, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	var query [12]byte // STORAGE_PROPERTY_QUERY: StorageDeviceProperty, PropertyStandardQuery
	var out [1024]byte
	var n uint32
	const ioctlStorageQueryProperty = 0x2D1400
	if windows.DeviceIoControl(h, ioctlStorageQueryProperty, &query[0], uint32(len(query)), &out[0], uint32(len(out)), &n, nil) != nil || n < 32 {
		return false
	}
	const busTypeUSB = 7
	return *(*uint32)(unsafe.Pointer(&out[28])) == busTypeUSB
}

func freeSpace(dir string) int64 {
	p, _ := windows.UTF16PtrFromString(dir)
	var free uint64
	if windows.GetDiskFreeSpaceEx(p, &free, nil, nil) != nil {
		return 0
	}
	return int64(free)
}

// onlineOnly is true for OneDrive placeholders. Reading one would download it.
func onlineOnly(info os.FileInfo) bool {
	d, ok := info.Sys().(*syscall.Win32FileAttributeData)
	const offline, recallOnOpen, recallOnAccess = 0x1000, 0x40000, 0x400000
	return ok && d.FileAttributes&(offline|recallOnOpen|recallOnAccess) != 0
}

func openFile(p string) error {
	verb, _ := windows.UTF16PtrFromString("open")
	file, err := windows.UTF16PtrFromString(p)
	if err != nil {
		return err
	}
	return windows.ShellExecute(0, verb, file, nil, nil, windows.SW_SHOWNORMAL)
}

func showInFolder(p string) error {
	verb, _ := windows.UTF16PtrFromString("open")
	exe, _ := windows.UTF16PtrFromString("explorer.exe")
	args, err := windows.UTF16PtrFromString(`/select,"` + filepath.Clean(p) + `"`)
	if err != nil {
		return err
	}
	return windows.ShellExecute(0, verb, exe, args, nil, windows.SW_SHOWNORMAL)
}

func homeFolders() (pictures, desktop, downloads string) {
	get := func(id *windows.KNOWNFOLDERID) string {
		p, _ := windows.KnownFolderPath(id, 0)
		return p
	}
	return get(windows.FOLDERID_Pictures), get(windows.FOLDERID_Desktop), get(windows.FOLDERID_Downloads)
}

// protect ties the Immich key to this Windows account.
func protect(b []byte) ([]byte, error) {
	in := windows.DataBlob{Size: uint32(len(b)), Data: &b[0]}
	var out windows.DataBlob
	if err := windows.CryptProtectData(&in, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out); err != nil {
		return nil, err
	}
	return takeBlob(out), nil
}

func unprotect(b []byte) ([]byte, error) {
	if len(b) == 0 {
		return nil, errors.New("empty")
	}
	in := windows.DataBlob{Size: uint32(len(b)), Data: &b[0]}
	var out windows.DataBlob
	if err := windows.CryptUnprotectData(&in, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out); err != nil {
		return nil, err
	}
	return takeBlob(out), nil
}

func takeBlob(d windows.DataBlob) []byte {
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(d.Data)))
	return append([]byte(nil), unsafe.Slice(d.Data, d.Size)...)
}

var (
	shell32         = windows.NewLazySystemDLL("shell32.dll")
	gdi32           = windows.NewLazySystemDLL("gdi32.dll")
	createItem      = shell32.NewProc("SHCreateItemFromParsingName")
	createDC        = gdi32.NewProc("CreateCompatibleDC")
	deleteDC        = gdi32.NewProc("DeleteDC")
	deleteObject    = gdi32.NewProc("DeleteObject")
	getDIBits       = gdi32.NewProc("GetDIBits")
	getObject       = gdi32.NewProc("GetObjectW")
	iidImageFactory = windows.GUID{Data1: 0xbcc18b79, Data2: 0xba16, Data3: 0x442f, Data4: [8]byte{0x80, 0xc4, 0x8a, 0x59, 0xc3, 0x0c, 0x46, 0x3b}}
)

// shellThumbnail asks Windows for the picture Explorer would show. That covers
// videos and any image format Windows has a codec for.
func shellThumbnail(path string, size int) image.Image {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := windows.CoInitializeEx(0, windows.COINIT_APARTMENTTHREADED); err != nil && err != syscall.Errno(1) {
		return nil
	}
	defer windows.CoUninitialize()
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil
	}
	var factory *struct{ vtbl *[4]uintptr } // QueryInterface, AddRef, Release, GetImage
	if hr, _, _ := createItem.Call(uintptr(unsafe.Pointer(name)), 0, uintptr(unsafe.Pointer(&iidImageFactory)), uintptr(unsafe.Pointer(&factory))); hr != 0 || factory == nil {
		return nil
	}
	self := uintptr(unsafe.Pointer(factory))
	defer syscall.SyscallN(factory.vtbl[2], self)
	const thumbnailOnly, biggerOK = 0x8, 0x1
	var bitmap uintptr
	dims := uintptr(uint32(size)) | uintptr(uint32(size))<<32 // SIZE, passed by value
	if hr, _, _ := syscall.SyscallN(factory.vtbl[3], self, dims, thumbnailOnly|biggerOK, uintptr(unsafe.Pointer(&bitmap))); hr != 0 || bitmap == 0 {
		return nil
	}
	defer deleteObject.Call(bitmap)
	var bm struct {
		Type, Width, Height, WidthBytes int32
		Planes, BitsPixel               uint16
		Bits                            uintptr
	}
	if n, _, _ := getObject.Call(bitmap, unsafe.Sizeof(bm), uintptr(unsafe.Pointer(&bm))); n == 0 || bm.Width <= 0 || bm.Height <= 0 || bm.Width > 10000 || bm.Height > 10000 {
		return nil
	}
	header := struct {
		Size          uint32
		Width, Height int32
		Planes, Bits  uint16
		Rest          [6]uint32
	}{Size: 40, Width: bm.Width, Height: -bm.Height, Planes: 1, Bits: 32}
	img := image.NewRGBA(image.Rect(0, 0, int(bm.Width), int(bm.Height)))
	dc, _, _ := createDC.Call(0)
	defer deleteDC.Call(dc)
	if n, _, _ := getDIBits.Call(dc, bitmap, 0, uintptr(bm.Height), uintptr(unsafe.Pointer(&img.Pix[0])), uintptr(unsafe.Pointer(&header)), 0); n == 0 {
		return nil
	}
	for i := 0; i < len(img.Pix); i += 4 { // BGRA to RGBA
		img.Pix[i], img.Pix[i+2], img.Pix[i+3] = img.Pix[i+2], img.Pix[i], 255
	}
	return img
}
