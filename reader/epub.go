package reader

// EPUB 支持：解析 container.xml → OPF → spine 顺序的 XHTML 文档，
// 抽取纯文本后复用 TXT 的分章/分句管线（章节边界同样精确）。

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"net/url"
	"os"
	"path"
	"strings"
	"unicode/utf8"

	"golang.org/x/net/html"
)

type epubContainer struct {
	Rootfiles []struct {
		FullPath string `xml:"full-path,attr"`
	} `xml:"rootfiles>rootfile"`
}

type epubOPF struct {
	Manifest struct {
		Items []struct {
			ID        string `xml:"id,attr"`
			Href      string `xml:"href,attr"`
			MediaType string `xml:"media-type,attr"`
		} `xml:"item"`
	} `xml:"manifest"`
	Spine struct {
		Items []struct {
			IDref string `xml:"idref,attr"`
		} `xml:"itemref"`
	} `xml:"spine"`
}

// NewEPUB 加载 EPUB 并解析章节 + 分句
func NewEPUB(filePath string) (*Reader, error) {
	info, err := os.Stat(filePath)
	if err != nil {
		return nil, fmt.Errorf("stat 失败: %w", err)
	}

	zr, err := zip.OpenReader(filePath)
	if err != nil {
		return nil, fmt.Errorf("打开 EPUB 失败: %w", err)
	}
	defer zr.Close()

	files := make(map[string]*zip.File, len(zr.File))
	for _, f := range zr.File {
		files[f.Name] = f
	}

	// 1. container.xml → OPF 路径
	cf := files["META-INF/container.xml"]
	if cf == nil {
		return nil, fmt.Errorf("缺少 META-INF/container.xml")
	}
	var container epubContainer
	if err := xmlUnmarshal(cf, &container); err != nil {
		return nil, fmt.Errorf("解析 container.xml 失败: %w", err)
	}
	if len(container.Rootfiles) == 0 {
		return nil, fmt.Errorf("container.xml 未定义 rootfile")
	}
	opfPath := resolveZipPath("", container.Rootfiles[0].FullPath)

	// 2. OPF → manifest + spine
	of := files[opfPath]
	if of == nil {
		return nil, fmt.Errorf("缺少 OPF 文件: %s", opfPath)
	}
	var opf epubOPF
	if err := xmlUnmarshal(of, &opf); err != nil {
		return nil, fmt.Errorf("解析 OPF 失败: %w", err)
	}
	manifest := make(map[string]string, len(opf.Manifest.Items))
	for _, item := range opf.Manifest.Items {
		if item.MediaType == "application/xhtml+xml" || item.MediaType == "text/html" {
			manifest[item.ID] = item.Href
		}
	}
	opfDir := path.Dir(opfPath)

	// 3. 逐 spine 文档抽文本 → 复用分章/分句管线
	var chapters []Chapter
	var sentences []string
	seq := 0
	for _, ref := range opf.Spine.Items {
		href, ok := manifest[ref.IDref]
		if !ok {
			continue
		}
		df := files[resolveZipPath(opfDir, href)]
		if df == nil {
			continue
		}
		title, text := htmlToText(df)
		if strings.TrimSpace(text) == "" {
			continue // 封面、空白页
		}
		blocks := parseChapterBlocks(text)
		// 单块且没有内部章节标题时，用文档自身的标题（h1-h6 / <title>）作章节名
		if len(blocks) == 1 && blocks[0].title == "正文" && title != "" {
			blocks[0].title = title
		}
		for _, b := range blocks {
			ss := splitSentences(b.body)
			if len(ss) == 0 {
				continue
			}
			seq++
			ch := Chapter{
				Title:         b.title,
				StartIdx:      len(sentences),
				SentenceCount: len(ss),
				WordCount:     countRunes(ss),
			}
			if ch.Title == "正文" || ch.Title == "序章" {
				ch.Title = fmt.Sprintf("第%d节 %s", seq, firstNonEmpty(title, ch.Title))
			}
			chapters = append(chapters, ch)
			sentences = append(sentences, ss...)
		}
	}

	if len(chapters) == 0 {
		return nil, fmt.Errorf("EPUB 中未找到正文内容")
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

// ReadEPUBMeta 轻量元信息（不读正文，只数 spine 条目）
func ReadEPUBMeta(path string) (BookMeta, error) {
	info, err := os.Stat(path)
	if err != nil {
		return BookMeta{}, err
	}

	zr, err := zip.OpenReader(path)
	if err != nil {
		return BookMeta{}, err
	}
	defer zr.Close()

	files := make(map[string]*zip.File, len(zr.File))
	for _, f := range zr.File {
		files[f.Name] = f
	}
	cf := files["META-INF/container.xml"]
	if cf == nil {
		return BookMeta{}, fmt.Errorf("缺少 META-INF/container.xml")
	}
	var container epubContainer
	if err := xmlUnmarshal(cf, &container); err != nil {
		return BookMeta{}, err
	}
	count := 0
	if len(container.Rootfiles) > 0 {
		opfPath := resolveZipPath("", container.Rootfiles[0].FullPath)
		if of := files[opfPath]; of != nil {
			var opf epubOPF
			if err := xmlUnmarshal(of, &opf); err == nil {
				count = len(opf.Spine.Items)
			}
		}
	}

	return BookMeta{
		Path:         path,
		Title:        extractTitle(path),
		Size:         info.Size(),
		Modified:     info.ModTime(),
		HasChapter:   count > 1,
		ChapterCount: count,
	}, nil
}

// ========= 辅助 =========

func xmlUnmarshal(f *zip.File, v interface{}) error {
	rc, err := f.Open()
	if err != nil {
		return err
	}
	defer rc.Close()
	data, err := io.ReadAll(rc)
	if err != nil {
		return err
	}
	return xml.Unmarshal(data, v)
}

// resolveZipPath 相对 OPF 目录解析 zip 内路径（处理 URL 编码）
func resolveZipPath(baseDir, href string) string {
	if dec, err := url.PathUnescape(href); err == nil {
		href = dec
	}
	return path.Clean(path.Join(baseDir, href))
}

func firstNonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

// blockTags 块级元素：结束时补换行，保证段落边界成为分句依据
var blockTags = map[string]bool{
	"p": true, "div": true, "br": true,
	"h1": true, "h2": true, "h3": true, "h4": true, "h5": true, "h6": true,
	"li": true, "tr": true, "section": true, "article": true, "blockquote": true,
}

var skipTags = map[string]bool{
	"script": true, "style": true, "svg": true, "head": true,
}

// htmlToText 从 XHTML 文档抽取 (标题, 纯文本)
// 标题优先取第一个 h1-h6，否则取 <title>
func htmlToText(f *zip.File) (string, string) {
	rc, err := f.Open()
	if err != nil {
		return "", ""
	}
	defer rc.Close()
	data, err := io.ReadAll(rc)
	if err != nil {
		return "", ""
	}
	if !utf8.Valid(data) {
		data = []byte(decodeText(data)) // 少数 GBK 编码的 EPUB
	}
	doc, err := html.Parse(bytes.NewReader(data))
	if err != nil {
		return "", ""
	}

	var docTitle, heading string
	var body strings.Builder

	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && skipTags[n.Data] {
			return
		}
		if n.Type == html.TextNode {
			body.WriteString(html.UnescapeString(n.Data))
		}
		if n.Type == html.ElementNode {
			switch n.Data {
			case "title":
				docTitle = strings.TrimSpace(textContent(n))
				return // title 内容不进正文
			case "h1", "h2", "h3", "h4", "h5", "h6":
				if heading == "" {
					heading = strings.TrimSpace(textContent(n))
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
		if n.Type == html.ElementNode && blockTags[n.Data] {
			body.WriteString("\n")
		}
	}
	walk(doc)

	// 清理空白行
	var lines []string
	for _, line := range strings.Split(body.String(), "\n") {
		line = strings.Join(strings.Fields(line), " ")
		if line != "" {
			lines = append(lines, line)
		}
	}

	title := heading
	if title == "" {
		title = docTitle
	}
	return title, strings.Join(lines, "\n")
}

func textContent(n *html.Node) string {
	var sb strings.Builder
	var walk func(*html.Node)
	walk = func(c *html.Node) {
		if c.Type == html.TextNode {
			sb.WriteString(c.Data)
		}
		for gc := c.FirstChild; gc != nil; gc = gc.NextSibling {
			walk(gc)
		}
	}
	walk(n)
	return sb.String()
}
