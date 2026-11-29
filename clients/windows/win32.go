//go:build windows

package main

import (
	"errors"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

var (
	user32  = windows.NewLazySystemDLL("user32.dll")
	kernel  = windows.NewLazySystemDLL("kernel32.dll")
	wininet = windows.NewLazySystemDLL("wininet.dll")

	pMessageBox       = user32.NewProc("MessageBoxW")
	pOpenClipboard    = user32.NewProc("OpenClipboard")
	pCloseClipboard   = user32.NewProc("CloseClipboard")
	pGetClipboardData = user32.NewProc("GetClipboardData")
	pGlobalLock       = kernel.NewProc("GlobalLock")
	pGlobalUnlock     = kernel.NewProc("GlobalUnlock")
	pInternetSetOpt   = wininet.NewProc("InternetSetOptionW")
)

func messageBox(text string, isError bool) {
	t, _ := windows.UTF16PtrFromString(text)
	c, _ := windows.UTF16PtrFromString("Sallyport")
	flags := uintptr(0x40) // MB_ICONINFORMATION
	if isError {
		flags = 0x30 // MB_ICONWARNING
	}
	pMessageBox.Call(0, uintptr(unsafe.Pointer(t)), uintptr(unsafe.Pointer(c)), flags|0x10000) // MB_SETFOREGROUND
}

// singleInstance holds a named mutex for the life of the process.
func singleInstance() bool {
	name, _ := windows.UTF16PtrFromString(`Local\SallyportTray`)
	_, err := windows.CreateMutex(nil, false, name)
	return !errors.Is(err, windows.ERROR_ALREADY_EXISTS)
}

func readClipboard() (string, error) {
	const cfUnicodeText = 13
	if r, _, err := pOpenClipboard.Call(0); r == 0 {
		return "", err
	}
	defer pCloseClipboard.Call()
	h, _, err := pGetClipboardData.Call(cfUnicodeText)
	if h == 0 {
		return "", err
	}
	p, _, err := pGlobalLock.Call(h)
	if p == 0 {
		return "", err
	}
	defer pGlobalUnlock.Call(h)
	// p is memory the clipboard owns, not Go memory; convert without the
	// uintptr-to-pointer pattern vet rejects.
	return windows.UTF16PtrToString(*(**uint16)(unsafe.Pointer(&p))), nil
}

const internetSettings = `Software\Microsoft\Windows\CurrentVersion\Internet Settings`

// proxySettings is the part of the per-user proxy setup Sallyport changes.
type proxySettings struct {
	Enable   uint32 `json:"enable"`
	Server   string `json:"server"`
	Override string `json:"override"`
}

// bypass keeps local and private addresses off the proxy.
const bypass = "localhost;127.*;10.*;172.16.*;172.17.*;172.18.*;172.19.*;172.20.*;172.21.*;172.22.*;" +
	"172.23.*;172.24.*;172.25.*;172.26.*;172.27.*;172.28.*;172.29.*;172.30.*;172.31.*;192.168.*;<local>"

// setProxy points the system proxy at addr and returns what it was before.
func setProxy(addr string) (*proxySettings, error) {
	k, err := registry.OpenKey(registry.CURRENT_USER, internetSettings, registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return nil, err
	}
	defer k.Close()
	old := &proxySettings{}
	if v, _, err := k.GetIntegerValue("ProxyEnable"); err == nil {
		old.Enable = uint32(v)
	}
	old.Server, _, _ = k.GetStringValue("ProxyServer")
	old.Override, _, _ = k.GetStringValue("ProxyOverride")
	if err := writeProxy(k, &proxySettings{Enable: 1, Server: addr, Override: bypass}); err != nil {
		return nil, err
	}
	return old, nil
}

func restoreProxy(p *proxySettings) {
	k, err := registry.OpenKey(registry.CURRENT_USER, internetSettings, registry.SET_VALUE)
	if err != nil {
		return
	}
	defer k.Close()
	_ = writeProxy(k, p)
}

func writeProxy(k registry.Key, p *proxySettings) error {
	if err := k.SetDWordValue("ProxyEnable", p.Enable); err != nil {
		return err
	}
	if err := k.SetStringValue("ProxyServer", p.Server); err != nil {
		return err
	}
	if err := k.SetStringValue("ProxyOverride", p.Override); err != nil {
		return err
	}
	// Tell running programs (browsers) the settings changed.
	const settingsChanged, refresh = 39, 37
	pInternetSetOpt.Call(0, settingsChanged, 0, 0)
	pInternetSetOpt.Call(0, refresh, 0, 0)
	return nil
}
