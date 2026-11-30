//go:build windows

package service

import (
	"fmt"
	"os"
	"runtime"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// A window of the tray's class receives WM_CLOSE; with none, the request fails
// so the caller falls back to Stop-ScheduledTask. The test window uses a class
// unique to this process, never the real tray class: a tray on the host, or
// TestWindowSmoke of internal/tray running beside this package, may own one
// (#2451), and a WM_CLOSE posted to it would close someone else's window.
func TestRequestTrayClose(t *testing.T) {
	class := fmt.Sprintf("CartographerTrayCloseTest-%d", os.Getpid())
	if err := closeWindowOfClass(class); err == nil {
		t.Fatal("no window of the test class exists, want an error")
	}

	got := make(chan struct{}, 1)
	ready := make(chan error, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		u32 := windows.NewLazySystemDLL("user32.dll")
		inst, _, _ := windows.NewLazySystemDLL("kernel32.dll").NewProc("GetModuleHandleW").Call(0)
		cls, _ := windows.UTF16PtrFromString(class)
		proc := syscall.NewCallback(func(hwnd, msg, wp, lp uintptr) uintptr {
			if msg == wmClose {
				got <- struct{}{}
				u32.NewProc("DestroyWindow").Call(hwnd) // leave no window behind for other tests
				u32.NewProc("PostQuitMessage").Call(0)
				return 0
			}
			r, _, _ := u32.NewProc("DefWindowProcW").Call(hwnd, msg, wp, lp)
			return r
		})
		wc := struct {
			size, style uint32
			wndProc     uintptr
			clsExtra    int32
			wndExtra    int32
			instance    uintptr
			icon        uintptr
			cursor      uintptr
			background  uintptr
			menu        *uint16
			className   *uint16
			iconSm      uintptr
		}{wndProc: proc, instance: inst, className: cls}
		wc.size = uint32(unsafe.Sizeof(wc))
		defer u32.NewProc("UnregisterClassW").Call(uintptr(unsafe.Pointer(cls)), inst)
		if a, _, e := u32.NewProc("RegisterClassExW").Call(uintptr(unsafe.Pointer(&wc))); a == 0 {
			ready <- e
			return
		}
		h, _, e := u32.NewProc("CreateWindowExW").Call(0, uintptr(unsafe.Pointer(cls)), uintptr(unsafe.Pointer(cls)), 0, 0, 0, 0, 0, 0, 0, inst, 0)
		if h == 0 {
			ready <- e
			return
		}
		ready <- nil
		var msg [64]byte // MSG is 48 bytes on 64-bit Windows
		for {
			r, _, _ := u32.NewProc("GetMessageW").Call(uintptr(unsafe.Pointer(&msg[0])), 0, 0, 0)
			if int32(r) <= 0 {
				return
			}
			u32.NewProc("DispatchMessageW").Call(uintptr(unsafe.Pointer(&msg[0])))
		}
	}()
	if err := <-ready; err != nil {
		t.Fatalf("test window: %v", err)
	}
	if err := closeWindowOfClass(class); err != nil {
		t.Fatalf("closeWindowOfClass: %v", err)
	}
	select {
	case <-got:
	case <-time.After(5 * time.Second):
		t.Fatal("the window never received WM_CLOSE")
	}
	select { // the window is destroyed and its class unregistered
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the test window was not torn down")
	}
}
