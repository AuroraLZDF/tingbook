package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"tingbook/engine"
	"tingbook/reader"

	"github.com/wailsapp/wails/v3/pkg/application"
)

// BookService 是前端能调用的所有 API 的封装
// Wails v3 通过 Services 暴露给前端，生成 TypeScript bindings
type BookService struct {
	booksMu sync.RWMutex
	books   map[string]*reader.Reader // path → Reader 实例

	mu        sync.Mutex                // 保护 engines 懒加载
	engines   map[int]*engine.Engine    // 模型索引 → 引擎（懒加载）
	modelDirs []string                  // 模型目录列表
	modelNames []string                 // 模型显示名
	speakerCounts []int                 // 各模型说话人数
	booksDir  string
}

// modelDisplayNames 已知模型的友好名称
var modelDisplayNames = map[string]string{
	"vits-melo-tts-zh_en": "Melo 中英",
	"vits-zh-aishell3":    "AISHELL3 中文",
}

// voiceID 编码：模型索引*1000 + 说话人ID
func encodeVoiceID(modelIdx, sid int) int { return modelIdx*1000 + sid }

func decodeVoiceID(voiceID int) (int, int) {
	if voiceID < 0 {
		voiceID = 0
	}
	return voiceID / 1000, voiceID % 1000
}

// NewBookService 创建并初始化 Service（modelDirs 为模型目录列表，第一个为默认）
func NewBookService(modelDirs []string) *BookService {
	s := &BookService{
		books:    make(map[string]*reader.Reader),
		engines:  make(map[int]*engine.Engine),
		modelDirs: modelDirs,
	}

	for _, dir := range modelDirs {
		base := filepath.Base(dir)
		name, ok := modelDisplayNames[base]
		if !ok {
			name = base
		}
		s.modelNames = append(s.modelNames, name)
	}

	// 默认模型常驻内存；其余模型只探测说话人数后释放，用到时再懒加载
	for i, dir := range modelDirs {
		eng, err := engine.New(engine.Config{ModelDir: dir, NumThreads: 2})
		if err != nil {
			fmt.Printf("⚠ TTS 模型加载失败 %s: %v\n", dir, err)
			s.speakerCounts = append(s.speakerCounts, 0)
			continue
		}
		s.speakerCounts = append(s.speakerCounts, eng.NumSpeakers())
		if i == 0 {
			s.engines[i] = eng
			fmt.Printf("✅ TTS 引擎就绪 [%s] | 采样率=%dHz | 说话人=%d\n", s.modelNames[i], eng.SampleRate(), eng.NumSpeakers())
		} else {
			count := eng.NumSpeakers()
			eng.Close()
			fmt.Printf("✅ TTS 模型可用 [%s] | 说话人=%d（懒加载）\n", s.modelNames[i], count)
		}
	}

	return s
}

// getEngine 懒加载指定模型的引擎
func (s *BookService) getEngine(modelIdx int) (*engine.Engine, error) {
	if modelIdx < 0 || modelIdx >= len(s.modelDirs) {
		modelIdx = 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if e, ok := s.engines[modelIdx]; ok && e != nil {
		return e, nil
	}
	eng, err := engine.New(engine.Config{ModelDir: s.modelDirs[modelIdx], NumThreads: 2})
	if err != nil {
		return nil, err
	}
	s.engines[modelIdx] = eng
	return eng, nil
}

// ========== 前端可调用的方法 ==========

// ScanBooks 扫描目录下的 TXT / EPUB 文件
func (s *BookService) ScanBooks(ctx context.Context, dir string) ([]map[string]interface{}, error) {
	if dir == "" {
		dir = s.booksDir
	}
	if _, err := os.Stat(dir); err != nil {
		return nil, fmt.Errorf("目录不存在: %s", dir)
	}

	var books []map[string]interface{}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasSuffix(strings.ToLower(name), ".txt") &&
			!strings.HasSuffix(strings.ToLower(name), ".epub") {
			continue
		}
		fullPath := filepath.Join(dir, name)
		info, err := os.Stat(fullPath)
		if err != nil {
			continue
		}
		meta, _ := reader.ReadMeta(fullPath)
		metaMap := readerMetaToMap(meta)
		metaMap["path"] = fullPath
		metaMap["size"] = info.Size()
		books = append(books, metaMap)
	}

	sort.Slice(books, func(i, j int) bool {
		return books[i]["title"].(string) < books[j]["title"].(string)
	})

	return books, nil
}

// OpenBook 打开一本书（绝对路径）
func (s *BookService) OpenBook(ctx context.Context, path string) (map[string]interface{}, error) {
	if path == "" {
		return nil, fmt.Errorf("path不能为空")
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("文件不存在: %s", path)
	}
	if info.IsDir() {
		return nil, fmt.Errorf("路径是目录: %s", path)
	}

	s.booksMu.RLock()
	rdr, cached := s.books[path]
	s.booksMu.RUnlock()

	if !cached {
		rdr, err = reader.NewAuto(path)
		if err != nil {
			return nil, fmt.Errorf("解析失败: %w", err)
		}
		s.booksMu.Lock()
		s.books[path] = rdr
		s.booksMu.Unlock()
	}

	meta, _ := reader.ReadMeta(path)
	return readerMetaToMap(meta), nil
}

// GetBookDetail 获取书籍详情（含章节列表）
func (s *BookService) GetBookDetail(ctx context.Context, path string) (map[string]interface{}, error) {
	s.booksMu.RLock()
	rdr, ok := s.books[path]
	s.booksMu.RUnlock()

	if !ok {
		return nil, fmt.Errorf("书未打开，请先调用 OpenBook")
	}

	meta, _ := reader.ReadMeta(path)
	result := readerMetaToMap(meta)

	// 加章节列表
	type chapterMap = map[string]interface{}
	var chapters []chapterMap
	for i, ch := range rdr.Chapters {
		chapters = append(chapters, chapterMap{
			"index":          i,
			"title":          ch.Title,
			"sentence_count": ch.SentenceCount,
			"start_idx":      ch.StartIdx,
		})
	}
	result["chapters"] = chapters

	return result, nil
}

// GetChapterSentences 获取章节的句子数组
func (s *BookService) GetChapterSentences(ctx context.Context, path string, chapterIdx int) ([]string, error) {
	s.booksMu.RLock()
	rdr, ok := s.books[path]
	s.booksMu.RUnlock()

	if !ok {
		return nil, fmt.Errorf("书未打开")
	}
	return rdr.ChapterContent(chapterIdx), nil
}

// Synthesize 把文本合成 WAV，返回 WAV 的字节数组
// speaker 是全局音色 ID（模型索引*1000 + 说话人ID）
// Wails v3 自动把 []byte 转成 Uint8Array，前端可以直接 new Blob([bytes], {type:'audio/wav'})
func (s *BookService) Synthesize(ctx context.Context, text string, speaker int, speed float64) ([]byte, int, error) {
	modelIdx, sid := decodeVoiceID(speaker)
	if len(s.modelDirs) == 0 {
		return nil, 0, fmt.Errorf("没有可用 TTS 模型")
	}
	if modelIdx >= len(s.modelDirs) || s.speakerCounts[modelIdx] <= 0 {
		modelIdx, sid = 0, 0
	}
	eng, err := s.getEngine(modelIdx)
	if err != nil {
		return nil, 0, fmt.Errorf("TTS 引擎加载失败: %w", err)
	}

	// engine.Synthesize 接受 float32 speed
	audio, err := eng.Synthesize(text, sid, float32(speed))
	if err != nil {
		return nil, 0, fmt.Errorf("合成失败: %w", err)
	}

	// 把 float32 Samples → 16-bit PCM → WAV
	wavBytes := float32ToWav(audio.Samples, audio.SampleRate)
	return wavBytes, audio.SampleRate, nil
}

// GetProgress 获取某本书的阅读进度
func (s *BookService) GetProgress(ctx context.Context, path string) (*reader.Progress, error) {
	progress, err := reader.LoadProgress(path)
	if err != nil {
		return &reader.Progress{FilePath: path, ChapterIdx: 0, SentenceIdx: 0}, nil
	}
	return progress, nil
}

// SaveProgress 保存阅读进度
func (s *BookService) SaveProgress(ctx context.Context, path string, chapterIdx, sentenceIdx int, speed float32, speaker int) error {
	return reader.SaveProgress(&reader.Progress{
		FilePath:    path,
		ChapterIdx:  chapterIdx,
		SentenceIdx: sentenceIdx,
		Speed:       speed,
		Speaker:     speaker,
	})
}

// voiceLimit 对外暴露的音色数量上限（多说话人模型均匀取样，减少选择负担）
const voiceLimit = 5

// GetVoices 列出全部模型的可用音色（聚合）
func (s *BookService) GetVoices(ctx context.Context) ([]map[string]interface{}, error) {
	var voices []map[string]interface{}
	for i := range s.modelDirs {
		n := s.speakerCounts[i]
		if n <= 0 {
			continue
		}
		if n == 1 {
			voices = append(voices, map[string]interface{}{
				"id":   encodeVoiceID(i, 0),
				"name": s.modelNames[i],
			})
		} else {
			// 多说话人模型：均匀取样 voiceLimit 个音色
			count := n
			if count > voiceLimit {
				count = voiceLimit
			}
			for k := 0; k < count; k++ {
				sid := k * (n - 1) / (count - 1)
				voices = append(voices, map[string]interface{}{
					"id":   encodeVoiceID(i, sid),
					"name": fmt.Sprintf("%s · 音色%02d", s.modelNames[i], k+1),
				})
			}
		}
	}
	return voices, nil
}

// GetTTSInfo 获取 TTS 引擎状态
func (s *BookService) GetTTSInfo(ctx context.Context) (map[string]interface{}, error) {
	if len(s.modelDirs) == 0 {
		return map[string]interface{}{
			"ready": false,
			"error": "没有可用 TTS 模型",
		}, nil
	}
	eng, err := s.getEngine(0)
	if err != nil {
		return map[string]interface{}{
			"ready": false,
			"error": err.Error(),
		}, nil
	}
	return map[string]interface{}{
		"ready":        true,
		"sample_rate":  eng.SampleRate(),
		"num_speakers": s.speakerCounts[0],
		"model_dir":    s.modelDirs[0],
	}, nil
}

// SetBooksDir 设置书籍默认目录（持久化）
func (s *BookService) SetBooksDir(ctx context.Context, dir string) error {
	s.booksDir = dir
	cfgDir, _ := os.UserConfigDir()
	configPath := filepath.Join(cfgDir, "book-reader-app", "config.json")
	os.MkdirAll(filepath.Dir(configPath), 0755)
	cfg := map[string]string{"books_dir": dir}
	data, _ := json.MarshalIndent(cfg, "", "  ")
	return os.WriteFile(configPath, data, 0644)
}

// GetBooksDir 获取书籍默认目录
func (s *BookService) GetBooksDir(ctx context.Context) (string, error) {
	if s.booksDir != "" {
		return s.booksDir, nil
	}
	cfgDir, _ := os.UserConfigDir()
	configPath := filepath.Join(cfgDir, "book-reader-app", "config.json")
	if data, err := os.ReadFile(configPath); err == nil {
		var cfg map[string]string
		if json.Unmarshal(data, &cfg) == nil && cfg["books_dir"] != "" {
			s.booksDir = cfg["books_dir"]
			return cfg["books_dir"], nil
		}
	}
	s.booksDir = defaultBooksDir()
	return s.booksDir, nil
}

// ========== 辅助函数 ==========

// ========= 睡眠定时器 =========

var (
	sleepMu     sync.Mutex
	sleepCancel context.CancelFunc
	sleepGen    int // 当前生效定时器的代号（用于判断到点时是否已被替换）
)

// SetSleepTimer 设置睡眠定时器（minutes<=0 表示取消）。
// 到点后向前端发 "sleep:pause" 事件暂停播放，并把窗口隐藏到托盘。
func (s *BookService) SetSleepTimer(ctx context.Context, minutes int) (map[string]interface{}, error) {
	sleepMu.Lock()
	defer sleepMu.Unlock()
	if sleepCancel != nil {
		sleepCancel()
		sleepCancel = nil
	}
	sleepGen++
	if minutes <= 0 {
		return map[string]interface{}{"active": false}, nil
	}
	gen := sleepGen
	timerCtx, cancel := context.WithCancel(context.Background())
	sleepCancel = cancel
	go func() {
		select {
		case <-timerCtx.Done(): // 被替换或取消
			return
		case <-time.After(time.Duration(minutes) * time.Minute):
		}
		sleepMu.Lock()
		isCurrent := sleepGen == gen
		if isCurrent {
			sleepCancel = nil
		}
		sleepMu.Unlock()
		if !isCurrent || mainWindow == nil {
			return
		}
		application.InvokeAsync(func() {
			mainWindow.EmitEvent("sleep:pause", true)
			mainWindow.Hide()
		})
	}()
	return map[string]interface{}{"active": true, "minutes": minutes}, nil
}

// ========= 内部工具 =========

func readerMetaToMap(meta reader.BookMeta) map[string]interface{} {
	return map[string]interface{}{
		"path":           meta.Path,
		"title":          meta.Title,
		"size":           meta.Size,
		"has_chapter":    meta.HasChapter,
		"chapter_count":  meta.ChapterCount,
		"modified":       meta.Modified.Format("2006-01-02T15:04:05Z07:00"),
	}
}

func defaultBooksDir() string {
	if d := os.Getenv("BOOKS_DIR"); d != "" {
		return d
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, "Books")
}

// float32ToWav 把 float32 PCM 样本转成带 16-bit WAV header 的字节数组
func float32ToWav(samples []float32, sampleRate int) []byte {
	const bitsPerSample = 16
	const numChannels = 1
	byteRate := sampleRate * numChannels * bitsPerSample / 8
	blockAlign := numChannels * bitsPerSample / 8
	dataSize := len(samples) * numChannels * bitsPerSample / 8
	fileSize := 44 + dataSize

	out := make([]byte, 0, fileSize)
	write := func(b []byte) { out = append(out, b...) }
	write16 := func(v uint16) { out = append(out, byte(v), byte(v>>8)) }
	write32 := func(v uint32) {
		out = append(out, byte(v), byte(v>>8), byte(v>>16), byte(v>>24))
	}

	write([]byte("RIFF"))
	write32(uint32(fileSize - 8))
	write([]byte("WAVE"))
	write([]byte("fmt "))
	write32(16)         // fmt chunk size
	write16(1)          // PCM
	write16(uint16(numChannels))
	write32(uint32(sampleRate))
	write32(uint32(byteRate))
	write16(uint16(blockAlign))
	write16(bitsPerSample)
	write([]byte("data"))
	write32(uint32(dataSize))

	// float32 → int16
	for _, s := range samples {
		if s > 1.0 {
			s = 1.0
		} else if s < -1.0 {
			s = -1.0
		}
		s16 := int16(s * 32767)
		write16(uint16(s16))
	}
	return out
}
