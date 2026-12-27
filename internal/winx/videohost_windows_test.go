package winx

import (
	"runtime"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The window is resized while it is being laid out, as when mpv's window (of
// another process) lets this thread take a message in between. Nothing of
// this is ever shown.
func TestLayoutDuringLayout(t *testing.T) {
	var host *VideoHost
	var parent uintptr
	depth := 0
	proc := windows.NewCallback(func(hwnd, msg, wp, lp uintptr) uintptr {
		if msg == 0x0046 /* WM_WINDOWPOSCHANGING */ && host != nil && depth == 0 {
			depth++
			procSetWindowPos.Call(parent, 0, 0, 0, 800, 600, swpNoMove|swpNoZOrder|swpNoActivate)
			host.Size()
			host.SetInsets(Insets{Top: 10})
		}
		r, _, _ := procDefWindowProcW.Call(hwnd, msg, wp, lp)
		return r
	})
	done := make(chan [2]rect, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		inst, _, _ := procGetModuleHandleW.Call(0)
		name := windows.StringToUTF16Ptr("MyPlayerGOLayoutTest" + time.Now().Format("150405.000000000"))
		wc := wndClassExW{WndProc: proc, Instance: windows.Handle(inst), ClassName: name}
		wc.Size = uint32(unsafe.Sizeof(wc))
		procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))
		plain := windows.StringToUTF16Ptr("Static")
		parent, _, _ = procCreateWindowExW.Call(wsExNoActivate, uintptr(unsafe.Pointer(plain)), 0, 0x80000000 /* WS_POPUP */, 0, 0, 200, 100, 0, 0, inst, 0)
		defer procDestroyWindow.Call(parent)
		h, err := NewVideoHost(parent)
		if err != nil {
			t.Error(err)
			done <- [2]rect{}
			return
		}
		child, _, _ := procCreateWindowExW.Call(0, uintptr(unsafe.Pointer(name)), 0, wsChild, 0, 0, 1, 1, h.HWND(), 0, inst, 0)
		host = h
		h.SetInsets(Insets{})
		var got [2]rect
		procGetClientRect.Call(h.HWND(), uintptr(unsafe.Pointer(&got[0])))
		procGetClientRect.Call(child, uintptr(unsafe.Pointer(&got[1])))
		if w, hh := h.Size(); w != got[0].Right || hh != got[0].Bottom {
			t.Errorf("noted as %d x %d", w, hh)
		}
		h.Destroy()
		done <- got
	}()
	select {
	case got := <-done:
		// Both windows end at the size of the second layout.
		if got[0] != got[1] || got[0].Right != 800 || got[0].Bottom >= 600 || got[0].Bottom < 560 || depth != 1 {
			t.Fatalf("the surface %+v, mpv's window %+v, %d in between", got[0], got[1], depth)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("stuck: a layout waits for the one it interrupted")
	}
}
