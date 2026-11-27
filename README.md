# TingBook — 离线听书

基于 Wails v3 + GTK3 的桌面听书应用，京东阅读风格 UI。完全离线运行：TXT / EPUB 本地解析 + sherpa-onnx 神经 TTS 语音合成，无需任何网络服务。

## 界面预览

![书架首页](asset/home-page.png)

![正文阅读与播放器](asset/book-adapter.png)

## 功能

- **书架**：扫描指定目录（递归）下的 TXT / EPUB 文件，自动识别章节与文件大小
- **编码自动识别**：UTF-8 / UTF-8 BOM / UTF-16 LE·BE / GB18030（兼容 GBK、GB2312），中文网文不乱码
- **精确分章分句**：先按章节标题切块、再逐章分句，章节边界精确；无章节文件自动合并为单章
- **逐句 TTS 播放**：双句预取队列（串行合成，点击跳句自动插队），句间衔接流畅
- **语速调节**：0.6x ~ 2.0x
- **睡眠定时**：15 / 30 / 45 / 60 分钟后自动暂停并隐藏到托盘
- **系统托盘常驻**：关闭窗口 = 隐藏到托盘，播放不中断；托盘菜单真正退出
- **全局快捷键**：`Ctrl+Shift+B` 任意界面唤起 / 隐藏窗口（X11 会话）
- **进度记忆**：每本书自动保存章节、句位置、语速、音色，重新打开恢复到上次收听处

## 快捷键（应用内）

| 按键 | 功能 |
|---|---|
| 空格 | 播放 / 暂停 |
| ← / → | 上一句 / 下一句 |
| Ctrl+Shift+B | 唤起 / 隐藏窗口（全局） |

## 项目结构

```
├── main.go            # 应用入口、窗口、托盘、快捷键
├── services.go        # BookService：前端可调用的全部 API（扫描/打开/合成/进度/定时）
├── tray.go            # 系统托盘、窗口关闭拦截、全局快捷键
├── reader/
│   ├── reader.go      # TXT：编码识别、章节解析、智能分句、进度持久化
│   ├── epub.go        # EPUB：container→OPF→spine 解析、HTML 抽文本
│   └── *_test.go      # 单元测试（编码/章节边界/流式扫描/EPUB）
├── engine/
│   └── engine.go      # sherpa-onnx TTS 引擎封装（多模型、懒加载）
├── frontend/          # 原生 TS + Vite，书架/阅读/播放器 UI
└── models/            # TTS 模型目录（运行时自动发现）
```

## TTS 模型

模型放在 `models/` 下，每个子目录含 `model.onnx` 即为一个可用模型，启动时自动扫描：

- **vits-melo-tts-zh_en**（默认，183M，44.1kHz）：中英混读，单音色
- 其他多说话人模型每个最多暴露 5 个音色（均匀取样，见 `services.go` 的 `voiceLimit`）

多说话人模型懒加载：不选其音色时不占内存。下载模型可从 sherpa-onnx 官方 releases 获取：

```bash
aria2c -x 16 "https://github.com/k2-fsa/sherpa-onnx/releases/download/tts-models/vits-melo-tts-zh_en.tar.bz2"
tar -xjf vits-melo-tts-zh_en.tar.bz2 -C models/
```

## 开发与构建

```bash
# 开发模式（GTK3）
wails3 dev -tags gtk3

# 生产构建（Taskfile 自动附加 -trimpath -ldflags="-w -s"，产物约 11M）
wails3 build -tags gtk3

# 一键出 deb 安装包（生产构建 + 二进制/图标/桌面入口 + TTS 模型，约 159M）
wails3 task linux:package:deb

# 运行测试
go test ./reader/
```

注意：`-tags` 多个标签必须用逗号分隔（如 `-tags "purego,gtk3"`），空格分隔会导致构建参数解析错误。

## 系统要求

- Linux + GTK3 / WebKit2GTK（Deepin / Ubuntu 等已验证）
- Go 1.26+、Node.js 24+（npm 安装前端依赖）
