//go:build windows

// Sallyport for Windows: a tray icon that runs the local proxy and points
// the system proxy at it. Left click turns it on and off; the right-click
// menu picks rule or global mode, the Brutal rate, and imports a share link.
package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"sync"

	"fyne.io/systray"

	"github.com/RHCloud1/sallyport/internal/client"
	"github.com/RHCloud1/sallyport/internal/link"
)

var version = "dev"

//go:embed icons/on.ico
var iconOn []byte

//go:embed icons/off.ico
var iconOff []byte

const defaultPort = 10808

type settings struct {
	Link    string `json:"link"`
	Mode    string `json:"mode"`
	Enabled bool   `json:"enabled"`
	Port    int    `json:"port"`
	// Brutal is the download Mbps asked of the server (TCP Brutal), 0 off.
	Brutal int `json:"brutal"`
	// Saved is the system proxy as it was before Sallyport turned it on.
	Saved *proxySettings `json:"saved,omitempty"`
}

type app struct {
	dir string

	mu     sync.Mutex
	set    settings
	cli    *client.Client
	cancel context.CancelFunc

	status, toggle, rule, global, imp, quit *systray.MenuItem
	brutal                                  *systray.MenuItem
	rates                                   []rateItem
}

type rateItem struct {
	mbps int
	item *systray.MenuItem
}

// brutalRates are the menu's choices; 0 leaves sending to the server's own
// congestion control.
var brutalRates = []int{0, 20, 50, 100, 200, 500}

func main() {
	if !singleInstance() {
		messageBox("Sallyport 已经在运行，请在任务栏右下角找到它。", false)
		return
	}
	dir := filepath.Join(os.Getenv("APPDATA"), "Sallyport")
	_ = os.MkdirAll(dir, 0o700)
	if lf, err := openLog(filepath.Join(dir, "sallyport.log")); err == nil {
		log.SetOutput(lf)
	} else {
		log.SetOutput(io.Discard)
	}
	a := &app{dir: dir}
	a.load()
	systray.Run(a.ready, a.exit)
}

func openLog(path string) (*os.File, error) {
	if st, err := os.Stat(path); err == nil && st.Size() > 1<<20 {
		_ = os.Rename(path, path+".old")
	}
	return os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
}

func (a *app) path() string { return filepath.Join(a.dir, "config.json") }

func (a *app) load() {
	a.set = settings{Mode: client.ModeRule, Port: defaultPort}
	if b, err := os.ReadFile(a.path()); err == nil {
		_ = json.Unmarshal(b, &a.set)
	}
	if a.set.Mode != client.ModeGlobal {
		a.set.Mode = client.ModeRule
	}
	if a.set.Port <= 0 || a.set.Port > 65535 {
		a.set.Port = defaultPort
	}
	if a.set.Brutal < 0 || a.set.Brutal > client.MaxBrutalMbps {
		a.set.Brutal = 0
	}
}

func (a *app) save() {
	b, _ := json.MarshalIndent(a.set, "", "  ")
	if err := os.WriteFile(a.path(), b, 0o600); err != nil {
		log.Printf("save settings: %v", err)
	}
}

func (a *app) ready() {
	systray.SetTitle("Sallyport")
	a.status = systray.AddMenuItem("", "")
	a.status.Disable()
	systray.AddSeparator()
	a.toggle = systray.AddMenuItemCheckbox("开启代理", "", false)
	systray.AddSeparator()
	a.rule = systray.AddMenuItemCheckbox("规则模式（国内直连）", "", false)
	a.global = systray.AddMenuItemCheckbox("全局模式", "", false)
	systray.AddSeparator()
	a.brutal = systray.AddMenuItem("", "线路丢包严重时，让服务器按你的下载带宽发送。填得比实际带宽高反而会变慢")
	for _, r := range brutalRates {
		a.rates = append(a.rates, rateItem{r, a.brutal.AddSubMenuItemCheckbox(rateName(r), "", false)})
	}
	systray.AddSeparator()
	a.imp = systray.AddMenuItem("从剪贴板导入链接", "复制 sallyport:// 链接后点这里")
	a.quit = systray.AddMenuItem("退出", "")
	systray.SetOnTapped(func() { a.setEnabled(!a.enabled()) })

	// A proxy left behind by a crash points at nothing; clear it first.
	if !a.set.Enabled && a.set.Saved != nil {
		restoreProxy(a.set.Saved)
		a.set.Saved = nil
		a.save()
	}
	a.refresh("")
	if a.set.Enabled {
		a.setEnabled(true)
	}

	for _, r := range a.rates {
		go func() {
			for range r.item.ClickedCh {
				a.setBrutal(r.mbps)
			}
		}()
	}
	go func() {
		for {
			select {
			case <-a.toggle.ClickedCh:
				a.setEnabled(!a.enabled())
			case <-a.rule.ClickedCh:
				a.setMode(client.ModeRule)
			case <-a.global.ClickedCh:
				a.setMode(client.ModeGlobal)
			case <-a.imp.ClickedCh:
				a.importLink()
			case <-a.quit.ClickedCh:
				systray.Quit()
				return
			}
		}
	}()
}

func (a *app) exit() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.stopLocked()
}

func (a *app) enabled() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.cli != nil
}

// refresh redraws the icon and menu; msg replaces the status line if set.
func (a *app) refresh(msg string) {
	a.mu.Lock()
	on, set := a.cli != nil, a.set
	a.mu.Unlock()
	name := "未导入链接"
	if l, err := link.Parse(set.Link); err == nil {
		name = l.Name
		if name == "" {
			name = l.Server
		}
	}
	modeName := map[string]string{client.ModeRule: "规则", client.ModeGlobal: "全局"}[set.Mode]
	if msg == "" {
		if on {
			msg = fmt.Sprintf("已开启 · %s · %s", modeName, name)
		} else {
			msg = "已关闭 · " + name
		}
	}
	a.status.SetTitle(msg)
	if on {
		systray.SetIcon(iconOn)
		a.toggle.Check()
	} else {
		systray.SetIcon(iconOff)
		a.toggle.Uncheck()
	}
	if set.Mode == client.ModeRule {
		a.rule.Check()
		a.global.Uncheck()
	} else {
		a.global.Check()
		a.rule.Uncheck()
	}
	a.brutal.SetTitle("暴力加速：" + rateName(set.Brutal))
	for _, r := range a.rates {
		if r.mbps == set.Brutal {
			r.item.Check()
		} else {
			r.item.Uncheck()
		}
	}
	systray.SetTooltip("Sallyport - " + msg)
}

func rateName(mbps int) string {
	if mbps == 0 {
		return "关闭（自动）"
	}
	return fmt.Sprintf("%d Mbps", mbps)
}

func (a *app) setEnabled(on bool) {
	err := func() error {
		a.mu.Lock()
		defer a.mu.Unlock()
		if !on {
			a.stopLocked()
			a.set.Enabled = false
			a.save()
			return nil
		}
		if a.cli != nil {
			return nil
		}
		if a.set.Link == "" {
			return errors.New("还没有导入链接：复制 sallyport:// 链接，然后右键图标选「从剪贴板导入链接」")
		}
		if err := a.startLocked(); err != nil {
			return err
		}
		a.set.Enabled = true
		a.save()
		return nil
	}()
	if err != nil {
		log.Print(err)
		a.refresh("")
		messageBox(err.Error(), true)
		return
	}
	a.refresh("")
}

func (a *app) startLocked() error {
	cfg, err := client.FromLink(a.set.Link)
	if err != nil {
		return fmt.Errorf("链接无效：%v", err)
	}
	cfg.Mode = a.set.Mode
	cfg.BrutalMbps = a.set.Brutal
	ln, port, err := listen(a.set.Port)
	if err != nil {
		return fmt.Errorf("无法监听本地端口：%v", err)
	}
	cfg.Listen = ln.Addr().String()
	ln.Close()
	cli, err := client.New(cfg)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		if err := cli.Run(ctx); err != nil {
			log.Printf("proxy stopped: %v", err)
			a.mu.Lock()
			if a.cli == cli {
				a.stopLocked()
			}
			a.mu.Unlock()
			a.refresh("出错已关闭：" + err.Error())
		}
	}()
	saved, err := setProxy("127.0.0.1:" + strconv.Itoa(port))
	if err != nil {
		cancel()
		return fmt.Errorf("设置系统代理失败：%v", err)
	}
	if a.set.Saved == nil {
		a.set.Saved = saved
	}
	a.cli, a.cancel = cli, cancel
	log.Printf("started on %s, %s mode, brutal %d Mbps", cfg.Listen, cfg.Mode, cfg.BrutalMbps)
	return nil
}

// listen takes the preferred port, or any free one when it is busy.
func listen(port int) (net.Listener, int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		ln, err = net.Listen("tcp", "127.0.0.1:0")
	}
	if err != nil {
		return nil, 0, err
	}
	return ln, ln.Addr().(*net.TCPAddr).Port, nil
}

func (a *app) stopLocked() {
	if a.cli == nil {
		return
	}
	a.cancel()
	a.cli, a.cancel = nil, nil
	if a.set.Saved != nil {
		restoreProxy(a.set.Saved)
		a.set.Saved = nil
	} else {
		restoreProxy(&proxySettings{})
	}
	a.save()
	log.Print("stopped")
}

func (a *app) setMode(mode string) {
	a.mu.Lock()
	a.set.Mode = mode
	if a.cli != nil {
		a.cli.SetMode(mode)
	}
	a.save()
	a.mu.Unlock()
	a.refresh("")
}

// setBrutal applies to new tunnels only, so a running proxy is restarted.
func (a *app) setBrutal(mbps int) {
	a.mu.Lock()
	a.set.Brutal = mbps
	running := a.cli != nil
	a.stopLocked()
	a.save()
	a.mu.Unlock()
	if running {
		a.setEnabled(true)
	} else {
		a.refresh("")
	}
}

func (a *app) importLink() {
	text, err := readClipboard()
	if err != nil {
		messageBox("读取剪贴板失败："+err.Error(), true)
		return
	}
	if _, err := client.FromLink(text); err != nil {
		messageBox("剪贴板里不是有效的 sallyport:// 链接。\n\n"+err.Error(), true)
		return
	}
	a.mu.Lock()
	a.set.Link = text
	running := a.cli != nil
	a.stopLocked()
	a.save()
	a.mu.Unlock()
	if running {
		a.setEnabled(true)
	} else {
		a.refresh("")
	}
	messageBox("导入成功。左键点击托盘图标即可开关代理。", false)
}
