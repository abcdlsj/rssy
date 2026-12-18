package internal

import (
	"strings"
	"testing"
	"time"
)

func TestShortTime(t *testing.T) {
	now := time.Now().Unix()
	if got := shortTime(now - 20); got != "now" {
		t.Fatalf("expected now, got %q", got)
	}
	if got := shortTime(now - 24*60); got != "24m" {
		t.Fatalf("expected 24m, got %q", got)
	}
	if got := shortTime(now - 3*3600); got != "3h" {
		t.Fatalf("expected 3h, got %q", got)
	}
	if got := shortTime(now - 2*86400); got != "2d" {
		t.Fatalf("expected 2d, got %q", got)
	}
}

func TestFeedInitials(t *testing.T) {
	cases := map[string]string{
		"Simon Willison": "SW",
		"少数派":           "少",
		"V2EX":          "V2",
		"Hacker News":   "HN",
		"":              "R",
	}
	for in, want := range cases {
		if got := feedInitials(in); got != want {
			t.Errorf("feedInitials(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSanitizeArticle(t *testing.T) {
	raw := `<div class="foo" style="color:red"><p onclick="alert(1)">Hello <strong>world</strong> and <a href="javascript:alert(1)">bad</a> <a href="https://example.com/a">good</a></p><script>evil()</script><img src="https://example.com/1x1.gif" width="1" height="1"/><img src="https://example.com/photo.jpg" alt="pic"/></div>`
	out, stats := sanitizeArticle(raw)

	if strings.Contains(out, "script") || strings.Contains(out, "onclick") || strings.Contains(out, "javascript:") || strings.Contains(out, "style=") {
		t.Fatalf("unsafe content remained: %s", out)
	}
	if strings.Contains(out, "1x1.gif") {
		t.Fatalf("tracking pixel not stripped: %s", out)
	}
	if !strings.Contains(out, `<a href="https://example.com/a" target="_blank" rel="noopener noreferrer">good</a>`) {
		t.Fatalf("safe link missing or malformed: %s", out)
	}
	if !strings.Contains(out, `<img src="https://example.com/photo.jpg" alt="pic" loading="lazy" decoding="async" />`) {
		t.Fatalf("safe image missing or malformed: %s", out)
	}
	if stats.images != 1 {
		t.Fatalf("expected 1 image, got %d", stats.images)
	}
}

func TestHostOf(t *testing.T) {
	if got := hostOf("https://www.simonwillison.net/2026/May/1/"); got != "simonwillison.net" {
		t.Fatalf("got %q", got)
	}
}
