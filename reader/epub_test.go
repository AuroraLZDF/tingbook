package reader

import (
	"archive/zip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 在临时目录构造一个最小合法 EPUB
func writeMinimalEPUB(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "test.epub")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	zw := zip.NewWriter(f)
	add := func(name, content string) {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		w.Write([]byte(content))
	}

	add("mimetype", "application/epub+zip")
	add("META-INF/container.xml", `<?xml version="1.0"?>
<container version="1.0" xmlns="urn:oasis:names:tc:opendocument:xmlns:container">
  <rootfiles><rootfile full-path="OEBPS/content.opf" media-type="application/oebps-package+xml"/></rootfiles>
</container>`)
	add("OEBPS/content.opf", `<?xml version="1.0"?>
<package xmlns="http://www.idpf.org/2007/opf" version="2.0" unique-identifier="id">
  <metadata/><manifest>
    <item id="c1" href="chap1.xhtml" media-type="application/xhtml+xml"/>
    <item id="c2" href="chap2.xhtml" media-type="application/xhtml+xml"/>
    <item id="cover" href="cover.xhtml" media-type="application/xhtml+xml"/>
  </manifest>
  <spine>
    <itemref idref="cover"/><itemref idref="c1"/><itemref idref="c2"/>
  </spine>
</package>`)
	add("OEBPS/cover.xhtml", `<html><body><div style="text-align:center"><img src="a.png"/></div></body></html>`)
	add("OEBPS/chap1.xhtml", `<html><head><title>第一章</title></head><body>
<h1>第一章 起点</h1><p>少年背起行囊，走出了山村。山路蜿蜒起伏。</p>
<p>夜幕降临时，他抵达了第一座城镇。</p></body></html>`)
	add("OEBPS/chap2.xhtml", `<html><head><title>第二章</title></head><body>
<h1>第二章 风云</h1><p>消息传遍江湖，各方势力闻风而动。一场大战一触即发。</p></body></html>`)

	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestNewEPUB(t *testing.T) {
	path := writeMinimalEPUB(t)
	r, err := NewAuto(path)
	if err != nil {
		t.Fatal(err)
	}

	// 封面页（无文本）应被跳过，剩 2 章
	if len(r.Chapters) != 2 {
		var titles []string
		for _, c := range r.Chapters {
			titles = append(titles, c.Title)
		}
		t.Fatalf("want 2 章, got=%d %v", len(r.Chapters), titles)
	}
	if !strings.Contains(r.Chapters[0].Title, "第一章") ||
		!strings.Contains(r.Chapters[1].Title, "第二章") {
		t.Fatalf("章节标题错误: %q / %q", r.Chapters[0].Title, r.Chapters[1].Title)
	}

	// 章节边界精确：第二章首句应含其正文
	ch2 := r.Chapters[1]
	first := r.Sentences[ch2.StartIdx]
	if !strings.Contains(first, "消息传遍江湖") {
		t.Fatalf("第二章起始句错误: %q", first)
	}
}

func TestEPUBMeta(t *testing.T) {
	path := writeMinimalEPUB(t)
	meta, err := ReadMeta(path)
	if err != nil {
		t.Fatal(err)
	}
	if meta.ChapterCount != 3 || !meta.HasChapter { // spine 含封面共 3 项
		t.Fatalf("meta want 3, got=%d hasChapter=%v", meta.ChapterCount, meta.HasChapter)
	}
	if meta.Title != "test" {
		t.Fatalf("标题提取错误: %q", meta.Title)
	}
}
