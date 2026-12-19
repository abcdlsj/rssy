package internal

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/charmbracelet/log"
)

var (
	buzzingMu                  sync.RWMutex
	globalBuzzingFeed          = BuzzingFeed{}
	globalBuzzingFeedUpdatedAt = time.Unix(0, 0)
	globalBuzzingFileModTime   = time.Unix(0, 0)
	buzzingFetchMu             sync.Mutex
	buzzingFetching            bool
	buzzingDoneCh              chan struct{}
	buzzingWarmupOnce          sync.Once
	buzzingRemoteEnv           = os.Getenv("BUZZING_REMOTE")
	buzzingFeedFileEnv         = orenv("BUZZING_FEED_FILE", "feed.json")
	buzzingHTTPClient          = &http.Client{Timeout: 15 * time.Second}
)

const buzzingCacheTTL = 2 * time.Hour

func shouldTryRemoteBuzzing() bool {
	return buzzingRemoteEnv == "true" || (buzzingRemoteEnv != "false" && os.Getenv("DEBUG") != "true")
}

// startBuzzingWarmup pre-warms the in-memory Buzzing feed on server boot and
// refreshes it periodically in the background so GET /stream never blocks.
func startBuzzingWarmup() {
	buzzingWarmupOnce.Do(func() {
		go func() {
			if buzzingRemoteEnv != "true" {
				if info, err := os.Stat(buzzingFeedFileEnv); err == nil && !info.IsDir() {
					_, _ = getBuzzingFeedWithStatus(false)
					return
				}
			}
			if !shouldTryRemoteBuzzing() {
				return
			}
			triggerBuzzingRefresh()
			tk := time.NewTicker(buzzingCacheTTL)
			defer tk.Stop()
			for range tk.C {
				triggerBuzzingRefresh()
			}
		}()
	})
}

// triggerBuzzingRefresh fetches remote Buzzing feed with singleflight coalescing.
func triggerBuzzingRefresh() <-chan struct{} {
	buzzingFetchMu.Lock()
	if buzzingFetching && buzzingDoneCh != nil {
		ch := buzzingDoneCh
		buzzingFetchMu.Unlock()
		return ch
	}
	ch := make(chan struct{})
	buzzingFetching = true
	buzzingDoneCh = ch
	buzzingFetchMu.Unlock()

	go func() {
		defer func() {
			buzzingFetchMu.Lock()
			buzzingFetching = false
			close(ch)
			buzzingFetchMu.Unlock()
		}()
		if feed, err := fetchRemoteBuzzingFeed(); err == nil && len(feed.Groups) > 0 {
			buzzingMu.Lock()
			globalBuzzingFeed = feed
			globalBuzzingFeedUpdatedAt = time.Now()
			buzzingMu.Unlock()
		}
	}()
	return ch
}

func getBuzzingFeedEvery12Hours() BuzzingFeed {
	return getBuzzingFeed(false)
}

func getBuzzingFeed(force bool) BuzzingFeed {
	feed, _ := getBuzzingFeedWithStatus(force)
	return feed
}

func getBuzzingFeedWithStatus(force bool) (BuzzingFeed, bool) {
	buzzingMu.RLock()
	cached := globalBuzzingFeed
	updatedAt := globalBuzzingFeedUpdatedAt
	fileMod := globalBuzzingFileModTime
	buzzingMu.RUnlock()

	// 1. Prefer local file when BUZZING_REMOTE != "true" and file exists.
	if buzzingRemoteEnv != "true" {
		if info, err := os.Stat(buzzingFeedFileEnv); err == nil && !info.IsDir() {
			if !force && len(cached.Groups) > 0 && info.ModTime().Equal(fileMod) {
				return cached, false
			}
			if feed, err := loadBuzzingFeedFile(buzzingFeedFileEnv); err == nil && len(feed.Groups) > 0 {
				buzzingMu.Lock()
				globalBuzzingFeed = feed
				globalBuzzingFeedUpdatedAt = time.Now()
				globalBuzzingFileModTime = info.ModTime()
				buzzingMu.Unlock()
				return feed, false
			}
		}
	}

	// 2. Return in-memory cache immediately unless forced (stale-while-revalidate).
	if !force && len(cached.Groups) > 0 {
		if time.Since(updatedAt) >= buzzingCacheTTL && shouldTryRemoteBuzzing() {
			triggerBuzzingRefresh()
		}
		return cached, false
	}

	// 3. Try remote buzzing.cc unless explicitly disabled or local DEBUG without remote flag.
	if shouldTryRemoteBuzzing() {
		ch := triggerBuzzingRefresh()
		if force {
			<-ch
		} else {
			// Cold cache: wait briefly so fast responses render directly,
			// but never hang navigation on mobile if upstream is slow.
			select {
			case <-ch:
			case <-time.After(1200 * time.Millisecond):
				buzzingMu.RLock()
				ready := globalBuzzingFeed
				buzzingMu.RUnlock()
				if len(ready.Groups) > 0 {
					return ready, false
				}
				return BuzzingFeed{}, true
			}
		}
		buzzingMu.RLock()
		ready := globalBuzzingFeed
		buzzingMu.RUnlock()
		if len(ready.Groups) > 0 {
			return ready, false
		}
	}

	// 4. Built-in realistic sample fallback for local preview / offline mode.
	feed := sampleBuzzingFeed()
	buzzingMu.Lock()
	globalBuzzingFeed = feed
	globalBuzzingFeedUpdatedAt = time.Now()
	buzzingMu.Unlock()
	return feed, false
}

func loadBuzzingFeedFile(path string) (BuzzingFeed, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		log.Errorf("failed to read buzzing feed %s: %v", path, err)
		return BuzzingFeed{}, err
	}
	var feed BuzzingFeed
	if err := json.Unmarshal(data, &feed); err != nil {
		log.Errorf("failed to unmarshal buzzing feed: %v", err)
		return BuzzingFeed{}, err
	}
	return feed, nil
}

func fetchRemoteBuzzingFeed() (BuzzingFeed, error) {
	req, err := http.NewRequest(http.MethodGet, "https://www.buzzing.cc/feed.json", nil)
	if err != nil {
		return BuzzingFeed{}, err
	}
	req.Header.Set("User-Agent", "RSSy/1.0 (+https://github.com/abcdlsj/rssy)")

	resp, err := buzzingHTTPClient.Do(req)
	if err != nil {
		log.Errorf("failed to get buzzing feed: %v", err)
		return BuzzingFeed{}, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		log.Errorf("failed to read buzzing feed: %v", err)
		return BuzzingFeed{}, err
	}

	var feed BuzzingFeed
	if err := json.Unmarshal(body, &feed); err != nil {
		log.Errorf("failed to unmarshal buzzing feed: %v", err)
		return BuzzingFeed{}, err
	}
	return feed, nil
}

type BuzzingFeed struct {
	Version         string         `json:"version"`
	Title           string         `json:"title"`
	Description     string         `json:"description"`
	Icon            string         `json:"icon"`
	AppleTouchIcon  string         `json:"_apple_touch_icon"`
	Favicon         string         `json:"favicon"`
	LatestBuildTime string         `json:"_latest_build_time"`
	Language        string         `json:"language"`
	SiteVersion     string         `json:"_site_version"`
	HomePageURL     string         `json:"home_page_url"`
	FeedURL         string         `json:"feed_url"`
	Sources         []interface{}  `json:"_sources"`
	IsLite          bool           `json:"_is_lite"`
	AdviceURL       string         `json:"_advice_url"`
	TitleSuffix     string         `json:"_title_suffix"`
	SiteTags        []string       `json:"_site_tags"`
	Groups          []BuzzingGroup `json:"_groups"`
}

type BuzzingGroup struct {
	Title               string        `json:"title"`
	Hostname            string        `json:"hostname"`
	SiteIdentifier      string        `json:"site_identifier"`
	HomePageURL         string        `json:"home_page_url"`
	HomePageNextURL     string        `json:"home_page_next_url"`
	AtomURL             string        `json:"atom_url"`
	HomePageLiteURL     string        `json:"home_page_lite_url"`
	HomePageNextLiteURL string        `json:"home_page_next_lite_url"`
	RemainingCount      int           `json:"remaining_count"`
	RemainingLabel      string        `json:"remaining_label"`
	Items               []BuzzingItem `json:"items"`
}

type BuzzingLink struct {
	URL  string `json:"url"`
	Name string `json:"name"`
}

type BuzzingAuthor struct {
	Name string `json:"name"`
	URL  string `json:"url"`
}

type BuzzingItem struct {
	Title             string `json:"title"`
	Summary           string `json:"summary"`
	ContentText       string `json:"content_text"`
	ContentHTML       string `json:"content_html"`
	ID                string `json:"id"`
	URL               string `json:"url"`
	DatePublished     string `json:"date_published"`
	DateModified      string `json:"date_modified"`
	OriginalPublished string `json:"_original_published"`
	OriginalLanguage  string `json:"_original_language"`
	Translations      struct {
		En struct {
			Title string `json:"title"`
		} `json:"en"`
		ZhHans struct {
			Title string `json:"title"`
		} `json:"zh-Hans"`
		Ja struct {
			Title string `json:"title"`
		} `json:"ja"`
		ZhHant struct {
			Title string `json:"title"`
		} `json:"zh-Hant"`
	} `json:"_translations"`
	Authors         []BuzzingAuthor `json:"authors"`
	Score           int             `json:"_score"`
	NumComments     int             `json:"_num_comments"`
	Links           []BuzzingLink   `json:"_links"`
	LiteContentHTML string          `json:"_lite_content_html"`
	Author          BuzzingAuthor   `json:"author"`
	SiteIdentifier  string          `json:"_site_identifier"`
	HumanTime       string          `json:"_human_time"`
	Category        string          `json:"_category"`
	Order           int             `json:"order"`
	Image           string          `json:"image,omitempty"`
	Tags            []string        `json:"tags,omitempty"`
	TitlePrefix     string          `json:"_title_prefix,omitempty"`
	TagLinks        []BuzzingLink   `json:"_tag_links,omitempty"`
}

func sampleBuzzingFeed() BuzzingFeed {
	now := time.Now().UTC()
	ts := func(hoursAgo float64) string {
		return now.Add(-time.Duration(hoursAgo * float64(time.Hour))).Format(time.RFC3339)
	}
	return BuzzingFeed{
		Title:       "Buzzing",
		HomePageURL: "https://www.buzzing.cc/",
		Groups: []BuzzingGroup{
			{
				Title:          "Hacker News",
				Hostname:       "hn.buzzing.cc",
				SiteIdentifier: "hn",
				Items: []BuzzingItem{
					{
						ID:                "hn-sqlite-wal-2026",
						Title:             "Why single-node SQLite with WAL beats distributed complexity for 95% of side projects",
						Summary:           "为什么单节点 SQLite + WAL 足以胜任 95% 的个人项目，而不是一上来就上分布式架构",
						ContentText:       "作者分享了三年生产环境运行单文件 SQLite 的真实基准数据：读写并发策略、热备份方案以及何时才真正需要迁移到 Postgres。",
						URL:               "https://news.ycombinator.com/item?id=43210001",
						Links:             []BuzzingLink{{URL: "https://litestream.io/blog/sqlite-in-production/", Name: "litestream.io"}},
						OriginalPublished: ts(1.5),
						Score:             512,
						NumComments:       184,
						Category:          "Tech",
						Tags:              []string{"sqlite", "database", "architecture"},
						Order:             1,
					},
					{
						ID:                "hn-local-first-sync",
						Title:             "Show HN: A 400-line CRDT sync engine for personal notes and bookmarks",
						Summary:           "Show HN：一个仅 400 行代码的个人笔记与书签 CRDT 同步引擎",
						ContentText:       "无需中心化服务，基于对象存储与增量日志实现多端毫秒级同步，适合自托管 Web App 与桌面端工具。",
						URL:               "https://news.ycombinator.com/item?id=43210002",
						Links:             []BuzzingLink{{URL: "https://localfirstweb.dev/", Name: "localfirstweb.dev"}},
						OriginalPublished: ts(4.0),
						Score:             328,
						NumComments:       92,
						Category:          "Tech",
						Tags:              []string{"crdt", "local-first", "sync"},
						Order:             2,
					},
					{
						ID:                "hn-macos-typography",
						Title:             "Notes on designing calm desktop software that feels native on macOS",
						Summary:           "关于设计克制、具有 macOS 原生质感的桌面软件的一些笔记",
						ContentText:       "讨论视觉层级、留白节奏、系统字体栈与微交互克制感，解释为什么好用的工具往往「不抢戏」。",
						URL:               "https://news.ycombinator.com/item?id=43210003",
						Links:             []BuzzingLink{{URL: "https://rauno.me/craft", Name: "rauno.me"}},
						OriginalPublished: ts(7.5),
						Score:             274,
						NumComments:       61,
						Category:          "Design",
						Tags:              []string{"design", "macos", "ui"},
						Order:             3,
					},
				},
			},
			{
				Title:          "GitHub Trending",
				Hostname:       "github.buzzing.cc",
				SiteIdentifier: "github",
				Items: []BuzzingItem{
					{
						ID:                "gh-tiny-recsys",
						Title:             "tiny-recsys: Zero-dependency personal feed ranker in Go",
						Summary:           "tiny-recsys：用纯 Go 实现的零依赖个人内容流排序引擎",
						ContentText:       "结合时间衰减热度、轻量词向量与同源打散，在单机 SQLite 上实现毫秒级个性化推荐。",
						URL:               "https://github.com/trending",
						Links:             []BuzzingLink{{URL: "https://github.com/trending/go", Name: "github.com"}},
						OriginalPublished: ts(2.2),
						Score:             410,
						NumComments:       38,
						Category:          "Open Source",
						Tags:              []string{"go", "recsys", "sqlite"},
						Order:             1,
					},
					{
						ID:                "gh-kubai-icons",
						Title:             "kubai-icons: Optical-balanced line icon set crafted for modern interfaces",
						Summary:           "kubai-icons：为现代界面打磨的光学均衡线性图标库",
						ContentText:       "统一 24px 网格与多档描边权重，内置中文语义标签与轻微交互动效规格。",
						URL:               "https://github.com/kubai087/kubai-icons",
						Links:             []BuzzingLink{{URL: "https://github.com/kubai087/kubai-icons", Name: "github.com"}},
						OriginalPublished: ts(5.5),
						Score:             295,
						NumComments:       24,
						Category:          "Design",
						Tags:              []string{"icons", "svg", "design"},
						Order:             2,
					},
				},
			},
			{
				Title:          "Product Hunt",
				Hostname:       "ph.buzzing.cc",
				SiteIdentifier: "ph",
				Items: []BuzzingItem{
					{
						ID:                "ph-calm-reader",
						Title:             "Paperstream — Read newsletters and RSS like a quiet Sunday paper",
						Summary:           "Paperstream：像周日晨报一样安静地阅读 Newsletter 与 RSS",
						ContentText:       "摒弃小红点和未读焦虑，用居中单栏排版把碎片订阅还原为连续阅读体验。",
						URL:               "https://www.producthunt.com/",
						Links:             []BuzzingLink{{URL: "https://www.producthunt.com/", Name: "producthunt.com"}},
						OriginalPublished: ts(3.1),
						Score:             386,
						NumComments:       54,
						Category:          "Product",
						Tags:              []string{"rss", "reading", "design"},
						Order:             1,
					},
					{
						ID:                "ph-menu-bar-studio",
						Title:             "Docklet — Minimalist menu bar widgets for indie developers",
						Summary:           "Docklet：面向独立开发者的极简 macOS 菜单栏状态组件",
						ContentText:       "一眼查看构建进度、额度消耗与本地端口状态，不打断当前工作流。",
						URL:               "https://www.producthunt.com/posts/docklet",
						Links:             []BuzzingLink{{URL: "https://www.producthunt.com/posts/docklet", Name: "producthunt.com"}},
						OriginalPublished: ts(9.0),
						Score:             198,
						NumComments:       29,
						Category:          "Product",
						Tags:              []string{"macos", "developer", "menubar"},
						Order:             2,
					},
				},
			},
			{
				Title:          "Reddit",
				Hostname:       "reddit.buzzing.cc",
				SiteIdentifier: "reddit",
				Items: []BuzzingItem{
					{
						ID:                "rd-selfhosted-minimal",
						Title:             "After 5 years of homelabbing, I replaced 18 Docker containers with 4 single-binary Go apps",
						Summary:           "折腾 HomeLab 五年后，我把 18 个 Docker 容器换成了 4 个单二进制 Go 应用",
						ContentText:       "内存占用从 14GB 降到 320MB，备份只需要一条 rsync，维护成本几乎归零。",
						URL:               "https://www.reddit.com/r/selfhosted/",
						Links:             []BuzzingLink{{URL: "https://www.reddit.com/r/selfhosted/", Name: "reddit.com"}},
						OriginalPublished: ts(2.8),
						Score:             640,
						NumComments:       142,
						Category:          "Self-Hosted",
						Tags:              []string{"selfhosted", "go", "homelab"},
						Order:             1,
					},
					{
						ID:                "rd-game-streaming-latency",
						Title:             "Measuring glass-to-glass latency over WebRTC on local Wi-Fi 6E vs wired Ethernet",
						Summary:           "实测 WebRTC 局域网串流在 Wi-Fi 6E 与有线以太网下的端到端延迟表现",
						ContentText:       "详细拆解编码、抖动缓冲与解码帧队列带来的毫秒级差异，给出低延迟调优参数。",
						URL:               "https://www.reddit.com/r/cloudygamer/",
						Links:             []BuzzingLink{{URL: "https://www.reddit.com/r/cloudygamer/", Name: "reddit.com"}},
						OriginalPublished: ts(11.0),
						Score:             215,
						NumComments:       47,
						Category:          "Tech",
						Tags:              []string{"webrtc", "streaming", "rust"},
						Order:             2,
					},
				},
			},
			{
				Title:          "少数派",
				Hostname:       "sspai.com",
				SiteIdentifier: "sspai",
				Items: []BuzzingItem{
					{
						ID:                "sspai-rss-rhythm",
						Title:             "重拾 RSS 的第三年：如何建立不焦虑的个人情报流",
						Summary:           "重拾 RSS 的第三年：如何建立不焦虑的个人情报流",
						ContentText:       "把信息源分成「必读关注」与「随缘热榜」两层，既不漏掉深度作者，也能顺手捕捉全网热点。",
						URL:               "https://sspai.com/",
						Links:             []BuzzingLink{{URL: "https://sspai.com/", Name: "sspai.com"}},
						OriginalPublished: ts(3.5),
						Score:             164,
						NumComments:       43,
						Category:          "Life",
						Tags:              []string{"rss", "阅读", "效率"},
						Order:             1,
					},
					{
						ID:                "sspai-desk-lighting",
						Title:             "长时间盯屏护眼指南：色温、环境光与屏幕反光的平衡",
						Summary:           "长时间盯屏护眼指南：色温、环境光与屏幕反光的平衡",
						ContentText:       "结合 20-20-20 护眼节奏与桌面背景光布置，显著降低夜间编码的眼部疲劳感。",
						URL:               "https://sspai.com/",
						Links:             []BuzzingLink{{URL: "https://sspai.com/", Name: "sspai.com"}},
						OriginalPublished: ts(13.5),
						Score:             128,
						NumComments:       31,
						Category:          "Life",
						Tags:              []string{"护眼", "效率", "桌面"},
						Order:             2,
					},
				},
			},
		},
	}
}
