// Package reader 负责 TXT 文件加载、编码识别、章节识别、智能分句、进度管理
package reader

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/encoding/unicode"
	"golang.org/x/text/transform"
)

// ========= 正则 =========

var (
	// 分句正则
	sentenceSplitRe = regexp.MustCompile(`[。！？!?;\n]+`)
	// 长句按逗号拆分
	longSentenceRe = regexp.MustCompile(`[，,]`)
	// 章节标题识别（支持多种格式）
	chapterRe = regexp.MustCompile(`^(\s*)(第[零一二三四五六七八九十百千万\d]+[章节回卷集篇部部]|[Cc]hapter\s+\d+|楔子|序[章]?|引子|尾声|后记|番外|序[文言]?|引言)\s*[:：]?\s*(.+)?$`)
)

// ========= 数据结构 =========

// BookMeta 书籍元信息（用于列表显示）
type BookMeta struct {
	Path       string    `json:"path"`
	Title      string    `json:"title"`
	Size       int64     `json:"size"`
	Modified   time.Time `json:"modified"`
	HasChapter bool      `json:"has_chapter"`
	ChapterCount int     `json:"chapter_count"`
}

// Chapter 章节
type Chapter struct {
	Title      string   `json:"title"`
	Sentences  []string `json:"-"` // 不在 API 直接返回
	StartIdx   int      `json:"start_idx"` // 在全书 Sentences 中的起始句索引
	SentenceCount int    `json:"sentence_count"`
	WordCount  int      `json:"word_count"`
}

// Reader TXT 阅读器
type Reader struct {
	FilePath  string    `json:"file_path"`
	Title     string    `json:"title"`
	Size      int64     `json:"size"`
	Modified  time.Time `json:"modified"`
	Chapters  []Chapter `json:"chapters"`
	Sentences []string  `json:"-"` // 全书句子数组
}

// Progress 阅读进度
type Progress struct {
	FilePath     string  `json:"file_path"`
	ChapterIdx   int     `json:"chapter_idx"`
	SentenceIdx  int     `json:"sentence_idx"` // 在全书 Sentences 中的绝对索引
	Speed        float32 `json:"speed"`
	Speaker      int     `json:"speaker"`
}

// ========= 编码识别与转码 =========

// decodeText 按字节特征识别编码并转为 UTF-8 字符串
// 支持：UTF-8 BOM / UTF-16 LE/BE BOM / 纯 UTF-8 / GB18030（兼容 GBK、GB2312）
func decodeText(data []byte) string {
	switch {
	case bytes.HasPrefix(data, []byte{0xEF, 0xBB, 0xBF}):
		return string(data[3:])
	case bytes.HasPrefix(data, []byte{0xFF, 0xFE}):
		out, _ := unicode.UTF16(unicode.LittleEndian, unicode.UseBOM).NewDecoder().Bytes(data[2:])
		return string(out)
	case bytes.HasPrefix(data, []byte{0xFE, 0xFF}):
		out, _ := unicode.UTF16(unicode.BigEndian, unicode.UseBOM).NewDecoder().Bytes(data[2:])
		return string(out)
	case utf8.Valid(data):
		return string(data)
	}
	// 非 UTF-8 的中文文本绝大多数是 GBK/GB2312/GB18030
	out, err := simplifiedchinese.GB18030.NewDecoder().Bytes(data)
	if err != nil || !utf8.Valid(out) {
		return string(data) // 兜底原样返回
	}
	return string(out)
}

// sampleSize 用于编码探测的取样字节数
const sampleSize = 64 * 1024

// newDecodedReader 返回一个把文件流按探测出的编码转为 UTF-8 的 Reader
func newDecodedReader(f *os.File) io.Reader {
	sample := make([]byte, sampleSize)
	n, _ := io.ReadFull(f, sample)
	sample = sample[:n]

	switch {
	case bytes.HasPrefix(sample, []byte{0xEF, 0xBB, 0xBF}):
		return io.MultiReader(bytes.NewReader(sample[3:]), f)
	case bytes.HasPrefix(sample, []byte{0xFF, 0xFE}):
		return transform.NewReader(io.MultiReader(bytes.NewReader(sample[2:]), f),
			unicode.UTF16(unicode.LittleEndian, unicode.UseBOM).NewDecoder())
	case bytes.HasPrefix(sample, []byte{0xFE, 0xFF}):
		return transform.NewReader(io.MultiReader(bytes.NewReader(sample[2:]), f),
			unicode.UTF16(unicode.BigEndian, unicode.UseBOM).NewDecoder())
	case utf8.Valid(sample):
		return io.MultiReader(bytes.NewReader(sample), f)
	default:
		return transform.NewReader(io.MultiReader(bytes.NewReader(sample), f),
			simplifiedchinese.GB18030.NewDecoder())
	}
}

// ========= 公共 API =========

// ScanBooks 扫描目录下的 TXT 文件（递归）
func ScanBooks(dir string) ([]BookMeta, error) {
	var books []BookMeta

	err := filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return nil // 跳过无权限目录
		}
		if info.IsDir() {
			return nil
		}
		ext := strings.ToLower(filepath.Ext(path))
		if ext != ".txt" {
			return nil
		}
		meta, err := ReadMeta(path)
		if err != nil {
			return nil
		}
		books = append(books, meta)
		return nil
	})

	return books, err
}

// ReadMeta 读取文件元信息（流式扫描，不整文件载入内存）
func ReadMeta(path string) (BookMeta, error) {
	if strings.EqualFold(filepath.Ext(path), ".epub") {
		return ReadEPUBMeta(path)
	}
	info, err := os.Stat(path)
	if err != nil {
		return BookMeta{}, err
	}

	f, err := os.Open(path)
	if err != nil {
		return BookMeta{}, err
	}
	defer f.Close()

	chapterCount := 0
	scanner := bufio.NewScanner(newDecodedReader(f))
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		if chapterRe.MatchString(strings.TrimSpace(scanner.Text())) {
			chapterCount++
		}
	}

	return BookMeta{
		Path:         path,
		Title:        extractTitle(path),
		Size:         info.Size(),
		Modified:     info.ModTime(),
		HasChapter:   chapterCount > 1,
		ChapterCount: chapterCount,
	}, nil
}

// NewAuto 按扩展名分派加载（.epub / 其他默认 TXT）
func NewAuto(path string) (*Reader, error) {
	if strings.EqualFold(filepath.Ext(path), ".epub") {
		return NewEPUB(path)
	}
	return New(path)
}

// New 加载完整 TXT，识别编码，按章节切块后逐章分句（章节边界精确）
func New(filePath string) (*Reader, error) {
	info, err := os.Stat(filePath)
	if err != nil {
		return nil, fmt.Errorf("stat 失败: %w", err)
	}

	data, err := os.ReadFile(filePath)
	if err != nil {
		return nil, fmt.Errorf("读取文件失败: %w", err)
	}

	text := decodeText(data)
	text = strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")

	// 1. 按章节标题切块（标题行不进入正文）
	blocks := parseChapterBlocks(text)

	// 2. 逐章分句，句子索引全程累加，章节边界天然精确
	var chapters []Chapter
	var sentences []string
	for _, b := range blocks {
		ss := splitSentences(b.body)
		ch := Chapter{
			Title:         b.title,
			StartIdx:      len(sentences),
			SentenceCount: len(ss),
			WordCount:     countRunes(ss),
		}
		chapters = append(chapters, ch)
		sentences = append(sentences, ss...)
	}

	// 没检测到任何章节时给一个默认章节（blocks 至少有 1 块，正常不会走到）
	if len(chapters) == 0 {
		chapters = append(chapters, Chapter{Title: "正文", StartIdx: 0, SentenceCount: len(sentences)})
	}

	return &Reader{
		FilePath:  filePath,
		Title:     extractTitle(filePath),
		Size:      info.Size(),
		Modified:  info.ModTime(),
		Chapters:  chapters,
		Sentences: sentences,
	}, nil
}

// ========= 章节解析 =========

// chapterBlock 一个章节块：标题 + 正文（不含标题行）
type chapterBlock struct {
	title string
	body  string
}

// parseChapterBlocks 按章节标题把全文切成块；没有任何标题时返回单块"正文"
func parseChapterBlocks(text string) []chapterBlock {
	var blocks []chapterBlock
	current := chapterBlock{title: "序章"}

	for _, rawLine := range strings.Split(text, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		if chapterRe.MatchString(line) {
			blocks = append(blocks, current)
			current = chapterBlock{title: normalizeChapterTitle(line)}
		} else {
			current.body += line + "\n"
		}
	}
	blocks = append(blocks, current)

	// 丢弃正文为空的引导伪章节（如文件直接以"第一章"开头时产生的空"序章"）
	if len(blocks) > 1 && blocks[0].title == "序章" && blocks[0].body == "" {
		blocks = blocks[1:]
	}

	// 全文没有匹配到任何章节标题：合并为单章"正文"
	if len(blocks) == 1 && blocks[0].title == "序章" {
		return []chapterBlock{{title: "正文", body: blocks[0].body}}
	}

	return blocks
}

func normalizeChapterTitle(line string) string {
	line = strings.TrimSpace(line)
	matches := chapterRe.FindStringSubmatch(line)
	if len(matches) >= 3 {
		// matches[2] 是"第X章"关键词，matches[3] 是标题剩余部分
		title := strings.TrimSpace(matches[2] + " " + matches[3])
		if title == "" {
			title = strings.TrimSpace(matches[2])
		}
		return title
	}
	return line
}

func countRunes(sentences []string) int {
	count := 0
	for _, s := range sentences {
		count += len([]rune(s))
	}
	return count
}

// ========= 分句 =========

func splitSentences(text string) []string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	// 破折号 melo 词表不认识（OOV 噪音），替换为逗号
	text = strings.ReplaceAll(text, "——", "，")
	text = strings.ReplaceAll(text, "—", "，")

	parts := sentenceSplitRe.Split(text, -1)

	var sentences []string
	var buf strings.Builder

	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}

		buf.WriteString(part)
		buf.WriteString("。")

		if buf.Len() > 150 {
			sentences = append(sentences, splitLong(buf.String())...)
			buf.Reset()
		}
	}

	if buf.Len() > 0 {
		sentences = append(sentences, buf.String())
	}

	for i, s := range sentences {
		sentences[i] = cleanPunc(s)
	}

	return sentences
}

func splitLong(s string) []string {
	var result []string
	clauses := longSentenceRe.Split(s, -1)
	var buf strings.Builder
	for _, c := range clauses {
		c = strings.TrimSpace(c)
		if c == "" {
			continue
		}
		if buf.Len() > 0 {
			buf.WriteString("，")
		}
		buf.WriteString(c)
		if buf.Len() >= 60 {
			buf.WriteString("。")
			result = append(result, buf.String())
			buf.Reset()
		}
	}
	if buf.Len() > 0 {
		buf.WriteString("。")
		result = append(result, buf.String())
	}
	return result
}

func cleanPunc(s string) string {
	s = regexp.MustCompile(`[。！？!?;]+。`).ReplaceAllString(s, "。")
	return strings.TrimRight(s, "。！？!?;")
}

func extractTitle(path string) string {
	base := path
	if idx := strings.LastIndex(base, "/"); idx >= 0 {
		base = base[idx+1:]
	}
	if idx := strings.LastIndex(base, "."); idx >= 0 {
		base = base[:idx]
	}
	return base
}

// ========= 查询接口 =========

// Total 返回总句数
func (r *Reader) Total() int { return len(r.Sentences) }

// Get 获取指定绝对索引的句子
func (r *Reader) Get(idx int) string {
	if idx < 0 || idx >= len(r.Sentences) {
		return ""
	}
	return r.Sentences[idx]
}

// IsValid 检查索引是否有效
func (r *Reader) IsValid(idx int) bool {
	return idx >= 0 && idx < len(r.Sentences)
}

// GetChapter 获取章节
func (r *Reader) GetChapter(chapterIdx int) *Chapter {
	if chapterIdx < 0 || chapterIdx >= len(r.Chapters) {
		return nil
	}
	return &r.Chapters[chapterIdx]
}

// ChapterContent 返回章节内所有句子
func (r *Reader) ChapterContent(chapterIdx int) []string {
	ch := r.GetChapter(chapterIdx)
	if ch == nil {
		return nil
	}
	start := ch.StartIdx
	end := start + ch.SentenceCount
	if end > len(r.Sentences) {
		end = len(r.Sentences)
	}
	return r.Sentences[start:end]
}

// SentenceChapterIdx 句子绝对索引 → 章节索引
func (r *Reader) SentenceChapterIdx(sentenceIdx int) int {
	for i := len(r.Chapters) - 1; i >= 0; i-- {
		if r.Chapters[i].StartIdx <= sentenceIdx {
			return i
		}
	}
	return 0
}

// ========= 进度持久化 =========

// ProgressFilePath 返回进度文件路径
func ProgressFilePath(filePath string) string {
	home, _ := os.UserHomeDir()
	safeName := strings.ReplaceAll(strings.ReplaceAll(filePath, "/", "_"), " ", "_")
	return fmt.Sprintf("%s/.book-reader-progress/%s.json", home, safeName)
}

// LoadProgress 加载进度
func LoadProgress(filePath string) (*Progress, error) {
	data, err := os.ReadFile(ProgressFilePath(filePath))
	if err != nil {
		return nil, err
	}
	var p Progress
	if err := json.Unmarshal(data, &p); err != nil {
		return nil, err
	}
	return &p, nil
}

// SaveProgress 保存进度
func SaveProgress(p *Progress) error {
	home, _ := os.UserHomeDir()
	dir := fmt.Sprintf("%s/.book-reader-progress", home)
	os.MkdirAll(dir, 0755)
	data, _ := json.MarshalIndent(p, "", "  ")
	return os.WriteFile(ProgressFilePath(p.FilePath), data, 0644)
}
