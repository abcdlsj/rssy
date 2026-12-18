package internal

import (
	"bytes"
	"fmt"
	"hash/fnv"
	"html/template"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

func shortTime(ts int64) string {
	if ts <= 0 {
		return ""
	}
	t := time.Unix(ts, 0)
	now := time.Now()
	diff := now.Sub(t)
	if diff < 0 {
		diff = 0
	}
	switch {
	case diff < time.Minute:
		return "now"
	case diff < time.Hour:
		return fmt.Sprintf("%dm", int(diff.Minutes()))
	case diff < 24*time.Hour:
		return fmt.Sprintf("%dh", int(diff.Hours()))
	case diff < 7*24*time.Hour:
		return fmt.Sprintf("%dd", int(diff.Hours()/24))
	case t.Year() == now.Year():
		return t.Format("Jan 2")
	default:
		return t.Format("Jan 2, 2006")
	}
}

func buzShortTime(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if tm, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return shortTime(tm.Unix())
	}
	if tm, err := time.Parse(time.RFC3339, raw); err == nil {
		return shortTime(tm.Unix())
	}
	return raw
}

func feedInitials(name string) string {
	s := strings.TrimSpace(name)
	if s == "" {
		return "R"
	}
	first, _ := utf8.DecodeRuneInString(s)
	if first > 127 && (unicode.Is(unicode.Han, first) || unicode.Is(unicode.Hiragana, first) || unicode.Is(unicode.Katakana, first) || unicode.Is(unicode.Hangul, first)) {
		return string(first)
	}
	fields := strings.FieldsFunc(s, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	if len(fields) >= 2 {
		r1, _ := utf8.DecodeRuneInString(fields[0])
		r2, _ := utf8.DecodeRuneInString(fields[1])
		return strings.ToUpper(string([]rune{r1, r2}))
	}
	if len(fields) == 1 {
		runes := []rune(fields[0])
		if len(runes) >= 2 {
			return strings.ToUpper(string(runes[:2]))
		}
		return strings.ToUpper(string(runes))
	}
	return strings.ToUpper(string(first))
}

func avatarTone(name string) string {
	h := fnv.New32a()
	_, _ = h.Write([]byte(strings.ToLower(strings.TrimSpace(name))))
	tones := []string{"av-1", "av-2", "av-3", "av-4"}
	return tones[int(h.Sum32())%len(tones)]
}

func hostOf(rawURL string) string {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Host == "" {
		return ""
	}
	return strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
}

var dropSubtreeTags = map[string]bool{
	"script":   true,
	"style":    true,
	"iframe":   true,
	"object":   true,
	"embed":    true,
	"form":     true,
	"input":    true,
	"button":   true,
	"textarea": true,
	"select":   true,
	"noscript": true,
	"svg":      true,
	"canvas":   true,
	"audio":    true,
	"video":    true,
	"source":   true,
	"meta":     true,
	"link":     true,
	"head":     true,
}

var allowedTags = map[string]bool{
	"p":          true,
	"br":         true,
	"hr":         true,
	"blockquote": true,
	"pre":        true,
	"code":       true,
	"strong":     true,
	"b":          true,
	"em":         true,
	"i":          true,
	"del":        true,
	"s":          true,
	"sub":        true,
	"sup":        true,
	"mark":       true,
	"ul":         true,
	"ol":         true,
	"li":         true,
	"a":          true,
	"img":        true,
	"h1":         true,
	"h2":         true,
	"h3":         true,
	"h4":         true,
	"h5":         true,
	"h6":         true,
	"figure":     true,
	"figcaption": true,
}

var voidTags = map[string]bool{
	"br":  true,
	"hr":  true,
	"img": true,
}

type richStats struct {
	textRunes int
	blocks    int
	images    int
}

func sanitizeArticle(raw string) (string, richStats) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", richStats{}
	}

	root := &html.Node{Type: html.ElementNode, DataAtom: atom.Div, Data: "div"}
	nodes, err := html.ParseFragment(strings.NewReader(raw), root)
	if err != nil {
		escaped := template.HTMLEscapeString(raw)
		return "<p>" + escaped + "</p>", richStats{textRunes: utf8.RuneCountInString(raw), blocks: 1}
	}

	var buf bytes.Buffer
	var stats richStats
	for _, n := range nodes {
		renderCleanNode(&buf, n, &stats)
	}
	out := strings.TrimSpace(buf.String())
	if out == "" {
		return "", stats
	}
	return out, stats
}

func sanitizeArticleHTML(raw string) template.HTML {
	out, _ := sanitizeArticle(raw)
	return template.HTML(out)
}

func hasRichBody(raw string) bool {
	_, stats := sanitizeArticle(raw)
	return stats.textRunes >= 12 || stats.images > 0
}

func isLongArticle(raw string) bool {
	_, stats := sanitizeArticle(raw)
	return stats.textRunes > 360 || stats.blocks >= 4 || stats.images >= 2
}

func isSafeURL(raw string, allowMailto bool) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https":
		return u.Host != ""
	case "mailto":
		return allowMailto
	default:
		return false
	}
}

func attrVal(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if strings.EqualFold(a.Key, key) {
			return strings.TrimSpace(a.Val)
		}
	}
	return ""
}

func isTrackingPixel(n *html.Node) bool {
	w := attrVal(n, "width")
	h := attrVal(n, "height")
	if w == "0" || w == "1" || h == "0" || h == "1" {
		return true
	}
	src := strings.ToLower(attrVal(n, "src"))
	return strings.Contains(src, "feedburner.com/~ff") ||
		strings.Contains(src, "pixel.wp.com") ||
		strings.Contains(src, "doubleclick.net")
}

func renderCleanNode(buf *bytes.Buffer, n *html.Node, stats *richStats) {
	switch n.Type {
	case html.TextNode:
		text := n.Data
		trimmed := strings.TrimSpace(text)
		if trimmed != "" {
			stats.textRunes += utf8.RuneCountInString(trimmed)
		}
		buf.WriteString(html.EscapeString(text))
	case html.ElementNode:
		tag := strings.ToLower(n.Data)
		if dropSubtreeTags[tag] {
			return
		}
		if !allowedTags[tag] {
			// Unwrap unknown/layout containers (div, span, section, table, etc.)
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				renderCleanNode(buf, c, stats)
			}
			if tag == "div" || tag == "tr" {
				buf.WriteString("\n")
			}
			return
		}

		if tag == "img" {
			src := attrVal(n, "src")
			if !isSafeURL(src, false) || isTrackingPixel(n) {
				return
			}
			alt := attrVal(n, "alt")
			stats.images++
			buf.WriteString(`<img src="`)
			buf.WriteString(html.EscapeString(src))
			buf.WriteString(`" alt="`)
			buf.WriteString(html.EscapeString(alt))
			buf.WriteString(`" loading="lazy" decoding="async" />`)
			return
		}

		if tag == "a" {
			href := attrVal(n, "href")
			if !isSafeURL(href, true) {
				for c := n.FirstChild; c != nil; c = c.NextSibling {
					renderCleanNode(buf, c, stats)
				}
				return
			}
			buf.WriteString(`<a href="`)
			buf.WriteString(html.EscapeString(href))
			buf.WriteString(`" target="_blank" rel="noopener noreferrer">`)
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				renderCleanNode(buf, c, stats)
			}
			buf.WriteString(`</a>`)
			return
		}

		// Normalize headings down to h3 so article titles stay top of hierarchy
		outTag := tag
		if tag == "h1" || tag == "h2" {
			outTag = "h3"
		}

		switch outTag {
		case "p", "blockquote", "pre", "li", "h3", "h4", "h5", "h6":
			stats.blocks++
		}

		if voidTags[outTag] {
			buf.WriteString("<" + outTag + " />")
			return
		}

		var inner bytes.Buffer
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			renderCleanNode(&inner, c, stats)
		}
		// Skip empty paragraphs/lists left behind after stripping scripts/pixels
		if (outTag == "p" || outTag == "blockquote" || outTag == "li" || outTag == "figure") && strings.TrimSpace(inner.String()) == "" {
			return
		}
		buf.WriteString("<" + outTag + ">")
		buf.Write(inner.Bytes())
		buf.WriteString("</" + outTag + ">")
	}
}
