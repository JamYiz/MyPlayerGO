//go:build windows

package winx

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

// AppID is the app in the Start menu's entry (build/windows' installer sets
// it; a portable copy makes no entry: two of one ID, and Windows lists only
// one of them). The media controls take the app's
// name and icon from the entry with the ID of the window they belong to;
// the ID the shell makes of a program's path they cut down to the file's
// name, which nothing has (未知应用). The taskbar follows along: windows and
// buttons pinned before take the entry's ID too, so they stay together
// (measured with the shell's own resolver).
const AppID = "WhiteBr1ck.MyPlayerGO"

const mygoClass = "MyGoApp"

var (
	procPropsForWindow = windows.NewLazySystemDLL("shell32.dll").NewProc("SHGetPropertyStoreForWindow")
	procFindWindowExW  = user32.NewProc("FindWindowExW")
	iidIPropertyStore  = windows.GUID{Data1: 0x886d8eeb, Data2: 0x8cf2, Data3: 0x4446, Data4: [8]byte{0x8d, 0x02, 0xcd, 0xba, 0x1d, 0xbd, 0xcf, 0x99}}
	// System.AppUserModel.ID
	pkeyAppID = struct {
		format windows.GUID
		id     uint32
	}{windows.GUID{Data1: 0x9f4c2855, Data2: 0x9f79, Data3: 0x4b39, Data4: [8]byte{0xa8, 0xd0, 0xe1, 0xd4, 0x2d, 0xe1, 0xd5, 0xf3}}, 5}
)

// propText is a PROPVARIANT that holds a text.
type propText struct {
	kind uint16
	_    [3]uint16
	text *uint16
	_    uintptr
}

const vtLPWSTR = 31

// setAppID writes the ID into a property store.
func setAppID(store uintptr) error {
	id, _ := windows.UTF16PtrFromString(AppID)
	v := propText{kind: vtLPWSTR, text: id}
	if hr := comCall(store, 6, uintptr(unsafe.Pointer(&pkeyAppID)), uintptr(unsafe.Pointer(&v))); int32(hr) < 0 { // SetValue
		return windows.Errno(hr)
	}
	if hr := comCall(store, 7); int32(hr) < 0 { // Commit
		return windows.Errno(hr)
	}
	return nil
}

// NameMediaControls gives the hidden window behind the media controls
// (mygo's) the app's ID. Call it on the main thread.
func NameMediaControls() {
	hwnd := ownWindow(mygoClass)
	if hwnd == 0 {
		return
	}
	var store uintptr
	if hr, _, _ := procPropsForWindow.Call(hwnd, uintptr(unsafe.Pointer(&iidIPropertyStore)), uintptr(unsafe.Pointer(&store))); int32(hr) >= 0 && store != 0 {
		_ = setAppID(store)
		comCall(store, vtRelease)
	}
}

// ownWindow is this process's top window of a class.
func ownWindow(class string) uintptr {
	name, err := windows.UTF16PtrFromString(class)
	if err != nil {
		return 0
	}
	var hwnd uintptr
	for {
		hwnd, _, _ = procFindWindowExW.Call(0, hwnd, uintptr(unsafe.Pointer(name)), 0)
		if hwnd == 0 {
			return 0
		}
		var pid uint32
		if _, _ = windows.GetWindowThreadProcessId(windows.HWND(hwnd), &pid); pid == windows.GetCurrentProcessId() {
			return hwnd
		}
	}
}
