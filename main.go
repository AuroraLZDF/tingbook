package main

import (
	"embed"
	"log"
	"os"
	"path/filepath"

	"github.com/wailsapp/wails/v3/pkg/application"
)

//go:embed all:frontend/dist
var assets embed.FS

// mainWindow 主窗口引用（托盘/睡眠定时器等后台逻辑使用）
var mainWindow application.Window

func init() {
	// 注册事件类型
	application.RegisterEvent[string]("progress")
	application.RegisterEvent[bool]("sleep:pause")
}

func main() {
	// 发现所有 TTS 模型目录（每个子目录含 model.onnx 即一个模型）
	modelDirs := resolveModelDirs()
	if len(modelDirs) == 0 {
		// 没找到模型时仍给出默认路径，便于日志提示
		exePath, _ := os.Executable()
		modelDirs = []string{filepath.Join(filepath.Dir(exePath), "models")}
	}

	// 创建 Service（第一个模型为默认，其余懒加载）
	bookService := NewBookService(modelDirs)

	app := application.New(application.Options{
		Name:        "tingbook",
		Description: "京东阅读风格离线听书 - 全平台版",
		Services: []application.Service{
			application.NewService(bookService),
		},
		Assets: application.AssetOptions{
			Handler: application.AssetFileServerFS(assets),
		},
		Mac: application.MacOptions{
			ApplicationShouldTerminateAfterLastWindowClosed: true,
		},
	})

	// 主窗口
	win := app.Window.NewWithOptions(application.WebviewWindowOptions{
		Title:  "离线听书 · TingBook",
		Width:  1280,
		Height: 800,
		MinWidth:  900,
		MinHeight: 600,
		BackgroundColour: application.NewRGB(6, 7, 15),
		URL:              "/",
	})

	// 系统托盘常驻 + 关闭窗口隐藏到托盘
	setupTray(app, win)
	mainWindow = win

	// 全局快捷键 Ctrl+Shift+B 唤起/隐藏
	setupGlobalShortcut(app, win)

	err := app.Run()
	if err != nil {
		log.Fatal(err)
	}
}

// resolveModelDirs 发现全部 TTS 模型目录：
// 依次查 exe 同目录/models、当前目录/models、旧项目目录，每个含 model.onnx 的子目录算一个模型。
// 若根目录直接含 model.onnx，则根目录本身算一个模型。
func resolveModelDirs() []string {
	var roots []string

	if exePath, err := os.Executable(); err == nil {
		roots = append(roots, filepath.Join(filepath.Dir(exePath), "models"))
	}
	if cwd, err := os.Getwd(); err == nil {
		roots = append(roots, filepath.Join(cwd, "models"))
	}
	if home, err := os.UserHomeDir(); err == nil {
		roots = append(roots,
			filepath.Join(home, "tingbook", "models"),
			filepath.Join(home, "book-reader-app", "models"), // 兼容旧目录
		)
	}
	// deb 安装后的系统模型目录（package:deb 任务把 models/ 装到这里）
	roots = append(roots, "/usr/local/share/tingbook/models")

	seen := map[string]bool{}
	var dirs []string
	add := func(d string) {
		if d == "" {
			return
		}
		if info, err := os.Stat(filepath.Join(d, "model.onnx")); err == nil && !info.IsDir() {
			// 按目录名去重（旧项目可能存在同名模型副本，新项目路径优先）
			base := filepath.Base(d)
			if !seen[base] {
				seen[base] = true
				dirs = append(dirs, d)
			}
		}
	}

	for _, root := range roots {
		// 根目录本身是一个模型
		add(root)
		// 或扫描一级子目录
		entries, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() {
				add(filepath.Join(root, e.Name()))
			}
		}
	}

	return dirs
}
