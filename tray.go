package main

import (
	_ "embed"
	"log"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
)

//go:embed build/appicon.png
var trayIcon []byte

// setupTray 创建系统托盘：常驻图标 + 菜单，并把"关闭窗口"改为隐藏到托盘。
// 真正退出只能通过托盘菜单的"退出"。
func setupTray(app *application.App, win application.Window) *application.SystemTray {
	tray := app.SystemTray.New()
	tray.SetIcon(trayIcon)
	tray.SetTooltip("离线听书 · TingBook")

	menu := app.Menu.New()
	menu.Add("显示 / 隐藏主窗口 (Ctrl+Shift+B)").OnClick(func(*application.Context) {
		toggleWindow(win)
	})
	menu.AddSeparator()
	menu.Add("退出").OnClick(func(*application.Context) {
		app.Quit()
	})
	tray.SetMenu(menu)

	// 左键单击托盘图标：切换窗口显隐
	tray.OnClick(func() {
		toggleWindow(win)
	})

	// 拦截窗口关闭 → 隐藏到托盘而不是退出
	win.RegisterHook(events.Common.WindowClosing, func(event *application.WindowEvent) {
		event.Cancel()
		win.Hide()
	})

	return tray
}

// toggleWindow 切换主窗口显隐（托盘单击 / 全局快捷键共用）
func toggleWindow(win application.Window) {
	if win.IsVisible() {
		win.Hide()
	} else {
		win.Show()
	}
}

// setupGlobalShortcut 注册全局快捷键：Ctrl+Shift+B 唤起/隐藏主窗口。
// 在 app.Run() 之前注册，绑定会在应用启动时生效；
// X11 会话下可用，Wayland 会话可能注册失败（仅记录日志，不影响运行）。
func setupGlobalShortcut(app *application.App, win application.Window) {
	if err := app.GlobalShortcut.Register("Ctrl+Shift+B", func() {
		toggleWindow(win)
	}); err != nil {
		log.Printf("全局快捷键注册失败（Wayland 会话下可能不可用）: %v", err)
	}
}
