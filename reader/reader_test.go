package reader

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/text/encoding/simplifiedchinese"
)

// GBK 编码文本应被正确解码
func TestDecodeGBK(t *testing.T) {
	src := "第一章 起点\n他缓缓睁开双眼，窗外晨光微亮。\n第二章 转折\n事情的走向出乎意料。"
	gbk, err := simplifiedchinese.GB18030.NewEncoder().Bytes([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	if got := decodeText(gbk); got != src {
		t.Fatalf("GBK 解码错误:\n got=%q\nwant=%q", got, src)
	}
	if got := decodeText([]byte(src)); got != src {
		t.Fatalf("UTF-8 解码错误: %q", got)
	}
}

// 章节边界必须精确：第 N 章的第一句必须属于第 N 章
func TestChapterBoundariesExact(t *testing.T) {
	src := "第一章 起点\n甲说了第一句话。乙回了一句。\n第二章 转折\n事情开始起变化。\n第三章 结局\n最后一切尘埃落定。"
	path := filepath.Join(t.TempDir(), "book.txt")
	if err := os.WriteFile(path, []byte(src), 0644); err != nil {
		t.Fatal(err)
	}

	r, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Chapters) != 3 {
		t.Fatalf("章节数 want=3 got=%d (%v)", len(r.Chapters), chapterTitles(r))
	}
	// 每章第一句应包含该章正文首句的关键词，而非上一章内容
	checks := []struct {
		title  string
		expect string
	}{
		{"第一章 起点", "甲说了第一句话"},
		{"第二章 转折", "事情开始起变化"},
		{"第三章 结局", "最后一切尘埃落定"},
	}
	for _, c := range checks {
		idx := -1
		for i, ch := range r.Chapters {
			if strings.Contains(ch.Title, strings.Split(c.title, " ")[1]) {
				idx = i
				break
			}
		}
		if idx < 0 {
			t.Fatalf("找不到章节 %s", c.title)
		}
		ch := r.Chapters[idx]
		if ch.SentenceCount == 0 || !strings.Contains(r.Sentences[ch.StartIdx], c.expect) {
			t.Fatalf("%s 起始句错误: got=%q want含=%q", c.title, r.Sentences[ch.StartIdx], c.expect)
		}
	}
}

// 无章节标题的文件应合并为单章
func TestNoChapterFallback(t *testing.T) {
	src := "只有一段正文。再一句。"
	path := filepath.Join(t.TempDir(), "plain.txt")
	os.WriteFile(path, []byte(src), 0644)
	r, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Chapters) != 1 || r.Chapters[0].Title != "正文" {
		t.Fatalf("want 单章[正文], got=%v", chapterTitles(r))
	}
	if r.Total() != len(r.Sentences) || r.Total() == 0 {
		t.Fatalf("句子数异常: %d", r.Total())
	}
}

// ReadMeta 流式扫描：章节计数应与 New 一致
func TestReadMetaStreaming(t *testing.T) {
	var b strings.Builder
	for i := 1; i <= 50; i++ {
		b.WriteString(strings.Repeat("x", 200))
		b.WriteString("\n")
		b.WriteString(titleN(i))
		b.WriteString("\n正文内容一句。")
		b.WriteString("\n")
	}
	path := filepath.Join(t.TempDir(), "big.txt")
	os.WriteFile(path, []byte(b.String()), 0644)

	meta, err := ReadMeta(path)
	if err != nil {
		t.Fatal(err)
	}
	if meta.ChapterCount != 50 || !meta.HasChapter {
		t.Fatalf("want 50 章, got=%d hasChapter=%v", meta.ChapterCount, meta.HasChapter)
	}
}

// GBK 大文件的流式元信息扫描
func TestReadMetaGBK(t *testing.T) {
	src := "第一章 开始\n内容。\n第二章 继续\n内容更多。"
	gbk, _ := simplifiedchinese.GB18030.NewEncoder().Bytes([]byte(src))
	path := filepath.Join(t.TempDir(), "gbk.txt")
	os.WriteFile(path, gbk, 0644)

	meta, err := ReadMeta(path)
	if err != nil {
		t.Fatal(err)
	}
	if meta.ChapterCount != 2 {
		t.Fatalf("GBK 流式扫描 want 2 章, got=%d", meta.ChapterCount)
	}
}

func chapterTitles(r *Reader) []string {
	var out []string
	for _, c := range r.Chapters {
		out = append(out, c.Title)
	}
	return out
}

func titleN(i int) string {
	return "第" + strconv.Itoa(i) + "章 标题" + strings.Repeat("甲", i)
}
