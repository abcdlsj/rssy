package internal

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"hash/fnv"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/log"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// Google Reader / FreshRSS 兼容 API（挂载在 /api/greader.php 下），
// 供 NetNewsWire、Reeder Classic、Unread、ReadKit 等原生客户端同步使用。

const (
	greaderReadingListStream = "user/-/state/com.google/reading-list"
	greaderReadState         = "user/-/state/com.google/read"
	greaderStarredState      = "user/-/state/com.google/starred"
	greaderItemIDPrefix      = "tag:google.com,2005:reader/item/"
	greaderSQLChunkSize      = 400
)

// greaderUIDCache 缓存每个用户的 numericID -> article.Uid 映射，
// 让 stream/items/contents 和 edit-tag 可以 O(1) 反查文章，无需修改数据库表结构。
type greaderUIDCache struct {
	mu    sync.RWMutex
	users map[string]map[int64]string
}

var globalGReaderIDs = &greaderUIDCache{
	users: make(map[string]map[int64]string),
}

func (c *greaderUIDCache) remember(email string, articles []Article) {
	if len(articles) == 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	m := c.users[email]
	if m == nil {
		m = make(map[int64]string, len(articles))
		c.users[email] = m
	}
	for _, a := range articles {
		if a.Uid != "" {
			m[articleNumericID(a.Uid)] = a.Uid
		}
	}
}

func (c *greaderUIDCache) lookup(email string, candidates []int64) (string, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	m := c.users[email]
	if m == nil {
		return "", false
	}
	for _, id := range candidates {
		if uid, ok := m[id]; ok {
			return uid, true
		}
	}
	return "", false
}

func (c *greaderUIDCache) rebuild(email string) {
	var uids []string
	if err := globalDB.Model(&Article{}).Where("email = ?", email).Pluck("uid", &uids).Error; err != nil {
		log.Errorf("greader rebuild uid cache: %v", err)
		return
	}
	m := make(map[int64]string, len(uids))
	for _, uid := range uids {
		if uid != "" {
			m[articleNumericID(uid)] = uid
		}
	}
	c.mu.Lock()
	c.users[email] = m
	c.mu.Unlock()
}

// articleNumericID 为文章 UUID 生成稳定的正 63 位整数 ID。
// NetNewsWire 的 ReaderAPI 严格要求 stream/items/ids 返回十进制整数字符串、
// stream/items/contents 返回对应的 16 位十六进制 tag:google.com,2005:reader/item/<hex>。
func articleNumericID(uid string) int64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(uid))
	id := int64(h.Sum64() & 0x7fffffffffffffff)
	if id == 0 {
		return 1
	}
	return id
}

func formatGReaderLongID(id int64) string {
	return fmt.Sprintf("%s%016x", greaderItemIDPrefix, uint64(id))
}

func parseGReaderItemIDCandidates(raw string) []int64 {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil
	}
	if strings.HasPrefix(s, greaderItemIDPrefix) {
		hexPart := strings.TrimPrefix(s, greaderItemIDPrefix)
		if u, err := strconv.ParseUint(hexPart, 16, 64); err == nil {
			return []int64{int64(u)}
		}
		return nil
	}
	var out []int64
	if d, err := strconv.ParseInt(s, 10, 64); err == nil {
		out = append(out, d)
	}
	if u, err := strconv.ParseUint(s, 16, 64); err == nil {
		v := int64(u)
		if len(out) == 0 || out[0] != v {
			out = append(out, v)
		}
	}
	return out
}

func resolveGReaderUIDs(email string, rawIDs []string) []string {
	if len(rawIDs) == 0 {
		return nil
	}
	parsed := make([][]int64, len(rawIDs))
	needsRebuild := false
	for i, raw := range rawIDs {
		cands := parseGReaderItemIDCandidates(raw)
		parsed[i] = cands
		if len(cands) > 0 {
			if _, ok := globalGReaderIDs.lookup(email, cands); !ok {
				needsRebuild = true
			}
		}
	}
	if needsRebuild {
		globalGReaderIDs.rebuild(email)
	}

	seen := make(map[string]struct{}, len(rawIDs))
	uids := make([]string, 0, len(rawIDs))
	for _, cands := range parsed {
		if len(cands) == 0 {
			continue
		}
		if uid, ok := globalGReaderIDs.lookup(email, cands); ok {
			if _, dup := seen[uid]; !dup {
				seen[uid] = struct{}{}
				uids = append(uids, uid)
			}
		}
	}
	return uids
}

// ---- Auth ----

// lookupGReaderCredentials 返回该邮箱对应的实际规范邮箱和 API 密码。
// 优先读 UserPreference.GReaderPassword，默认邮箱可回退到环境变量 GREADER_PASSWORD。
func lookupGReaderCredentials(email string) (string, string, bool) {
	email = strings.TrimSpace(email)
	if email == "" {
		return "", "", false
	}

	var pref UserPreference
	err := globalDB.Where("LOWER(email) = LOWER(?)", email).First(&pref).Error
	if err == nil && pref.GReaderPassword != "" {
		return pref.Email, pref.GReaderPassword, true
	}

	if strings.EqualFold(email, DefaultEmail) && GReaderPassword != "" {
		return DefaultEmail, GReaderPassword, true
	}

	return "", "", false
}

func greaderSign(purpose, email, password string) string {
	mac := hmac.New(sha256.New, CipherKey)
	_, _ = mac.Write([]byte(purpose + "\x00" + email + "\x00" + password))
	return hex.EncodeToString(mac.Sum(nil))
}

// makeGReaderAuthToken 生成不含 '=' 的无状态 Token（NetNewsWire 解析 ClientLogin 时按 '=' 分割且要求恰好两段）。
func makeGReaderAuthToken(email, password string) string {
	encEmail := base64.RawURLEncoding.EncodeToString([]byte(email))
	sig := greaderSign("greader-auth", email, password)
	return encEmail + "." + sig
}

func verifyGReaderAuthToken(token string) (string, string, bool) {
	parts := strings.SplitN(strings.TrimSpace(token), ".", 2)
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", "", false
	}
	rawEmail, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return "", "", false
	}
	email, password, ok := lookupGReaderCredentials(string(rawEmail))
	if !ok {
		return "", "", false
	}
	expected := greaderSign("greader-auth", email, password)
	if !hmac.Equal([]byte(parts[1]), []byte(expected)) {
		return "", "", false
	}
	return email, password, true
}

func extractGoogleLoginToken(authHeader string) string {
	h := strings.TrimSpace(authHeader)
	if h == "" {
		return ""
	}
	lower := strings.ToLower(h)
	const prefix = "googlelogin "
	if !strings.HasPrefix(lower, prefix) {
		return ""
	}
	rest := strings.TrimSpace(h[len(prefix):])
	if strings.HasPrefix(strings.ToLower(rest), "auth=") {
		return strings.TrimSpace(rest[5:])
	}
	return ""
}

// ---- Response structs ----

type greaderTag struct {
	ID   string `json:"id"`
	Type string `json:"type,omitempty"`
}

type greaderTagList struct {
	Tags []greaderTag `json:"tags"`
}

type greaderCategory struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

type greaderSubscription struct {
	ID         string            `json:"id"`
	Title      string            `json:"title"`
	Categories []greaderCategory `json:"categories"`
	URL        string            `json:"url"`
	HTMLURL    string            `json:"htmlUrl"`
	IconURL    string            `json:"iconUrl"`
}

type greaderSubscriptionList struct {
	Subscriptions []greaderSubscription `json:"subscriptions"`
}

type greaderItemRef struct {
	ID              string   `json:"id"`
	DirectStreamIDs []string `json:"directStreamIds,omitempty"`
	TimestampUsec   string   `json:"timestampUsec"`
}

type greaderItemIDsResponse struct {
	ItemRefs     []greaderItemRef `json:"itemRefs"`
	Continuation string           `json:"continuation,omitempty"`
}

type greaderHref struct {
	Href string `json:"href"`
	Type string `json:"type,omitempty"`
}

type greaderSummary struct {
	Content string `json:"content"`
}

type greaderOrigin struct {
	StreamID string `json:"streamId"`
	Title    string `json:"title"`
	HTMLURL  string `json:"htmlUrl,omitempty"`
}

type greaderItem struct {
	ID            string         `json:"id"`
	CrawlTimeMsec string         `json:"crawlTimeMsec"`
	TimestampUsec string         `json:"timestampUsec"`
	Published     int64          `json:"published"`
	Title         string         `json:"title"`
	Canonical     []greaderHref  `json:"canonical"`
	Alternate     []greaderHref  `json:"alternate"`
	Summary       greaderSummary `json:"summary"`
	Categories    []string       `json:"categories"`
	Origin        greaderOrigin  `json:"origin"`
}

type greaderStreamContents struct {
	ID           string        `json:"id"`
	Updated      int64         `json:"updated"`
	Items        []greaderItem `json:"items"`
	Continuation string        `json:"continuation,omitempty"`
}

type greaderUnreadCountItem struct {
	ID                      string `json:"id"`
	Count                   int    `json:"count"`
	NewestItemTimestampUsec string `json:"newestItemTimestampUsec"`
}

type greaderUnreadCountResponse struct {
	Max          int                      `json:"max"`
	UnreadCounts []greaderUnreadCountItem `json:"unreadcounts"`
}

// ---- Helpers ----

func feedOriginURL(rawURL string) string {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return rawURL
	}
	return u.Scheme + "://" + u.Host
}

func extractLabelName(tag string) string {
	idx := strings.Index(tag, "/label/")
	if idx < 0 {
		return ""
	}
	return strings.TrimSpace(tag[idx+len("/label/"):])
}

func isReadState(s string) bool {
	return strings.HasSuffix(s, "/state/com.google/read")
}

func isStarredState(s string) bool {
	return strings.HasSuffix(s, "/state/com.google/starred")
}

func isReadingListStream(s string) bool {
	return s == "" || strings.HasSuffix(s, "/state/com.google/reading-list")
}

func resolveGReaderFeed(email, streamID string) *Feed {
	s := strings.TrimSpace(streamID)
	if !strings.HasPrefix(s, "feed/") {
		return nil
	}
	rest := strings.TrimPrefix(s, "feed/")
	var feed Feed
	if id, err := strconv.ParseInt(rest, 10, 64); err == nil {
		if err := globalDB.Where("email = ? AND id = ?", email, id).First(&feed).Error; err == nil && feed.ID != 0 {
			return &feed
		}
	}
	if err := globalDB.Where("email = ? AND url = ?", email, rest).First(&feed).Error; err == nil && feed.ID != 0 {
		return &feed
	}
	return nil
}

func paramValues(c *gin.Context, key string) []string {
	var vals []string
	if c.Request.Method == http.MethodPost {
		_ = c.Request.ParseForm()
		vals = append(vals, c.Request.PostForm[key]...)
	}
	vals = append(vals, c.Request.URL.Query()[key]...)
	return vals
}

func paramFirst(c *gin.Context, key string) string {
	if c.Request.Method == http.MethodPost {
		if v := c.PostForm(key); v != "" {
			return v
		}
	}
	return c.Query(key)
}

func applyStreamFilter(q *gorm.DB, email, stream, exclude string) (*gorm.DB, bool) {
	if !isReadingListStream(stream) {
		switch {
		case isStarredState(stream):
			q = q.Where("favorite = ?", true)
		case isReadState(stream):
			q = q.Where("read = ?", true)
		case strings.HasPrefix(stream, "feed/"):
			feed := resolveGReaderFeed(email, stream)
			if feed == nil {
				return q, false
			}
			q = q.Where("feed_id = ?", feed.ID)
		case extractLabelName(stream) != "":
			label := extractLabelName(stream)
			var feedIDs []int64
			globalDB.Model(&Feed{}).Where("email = ? AND categories = ?", email, label).Pluck("id", &feedIDs)
			if len(feedIDs) == 0 {
				return q, false
			}
			q = q.Where("feed_id IN ?", feedIDs)
		}
	}

	if exclude != "" {
		switch {
		case isReadState(exclude):
			q = q.Where("read = ?", false)
		case isStarredState(exclude):
			q = q.Where("favorite = ?", false)
		}
	}

	return q, true
}

func buildGReaderItem(a Article, feeds map[int64]Feed) greaderItem {
	numID := articleNumericID(a.Uid)
	pubSec := a.PublishAt
	if pubSec <= 0 {
		pubSec = a.CreateAt
	}
	crawlSec := a.CreateAt
	if crawlSec <= 0 {
		crawlSec = pubSec
	}

	cats := []string{greaderReadingListStream}
	if a.Read {
		cats = append(cats, greaderReadState)
	}
	if a.Favorite {
		cats = append(cats, greaderStarredState)
	}

	feed := feeds[a.FeedID]
	if feed.Categories != "" {
		cats = append(cats, "user/-/label/"+feed.Categories)
	}

	originTitle := feed.Title
	if originTitle == "" {
		originTitle = a.Name
	}

	canonical := []greaderHref{}
	alternate := []greaderHref{}
	if a.Link != "" {
		canonical = []greaderHref{{Href: a.Link}}
		alternate = []greaderHref{{Href: a.Link, Type: "text/html"}}
	}

	return greaderItem{
		ID:            formatGReaderLongID(numID),
		CrawlTimeMsec: strconv.FormatInt(crawlSec*1000, 10),
		TimestampUsec: strconv.FormatInt(crawlSec*1000000, 10),
		Published:     pubSec,
		Title:         a.Title,
		Canonical:     canonical,
		Alternate:     alternate,
		Summary:       greaderSummary{Content: a.Content},
		Categories:    cats,
		Origin: greaderOrigin{
			StreamID: "feed/" + strconv.FormatInt(a.FeedID, 10),
			Title:    originTitle,
			HTMLURL:  feedOriginURL(feed.URL),
		},
	}
}

func userFeedMap(email string) map[int64]Feed {
	feeds := getFeeds(email)
	m := make(map[int64]Feed, len(feeds))
	for _, f := range feeds {
		m[f.ID] = f
	}
	return m
}

func ensureCategoryForUser(email, name string) {
	name = strings.TrimSpace(name)
	if name == "" {
		return
	}
	var count int64
	globalDB.Model(&Category{}).Where("name = ?", name).Count(&count)
	if count == 0 {
		if err := createCategory(name, "#0076d1", email); err != nil {
			log.Infof("greader auto-create category %s: %v", name, err)
		}
	}
}

// ---- Route registration ----

func registerGReaderRoutes(r *gin.Engine) {
	g := r.Group("/api/greader.php")

	// 登录获取 Auth token
	loginHandler := func(c *gin.Context) {
		rawEmail := strings.TrimSpace(paramFirst(c, "Email"))
		passwd := paramFirst(c, "Passwd")
		email, expected, ok := lookupGReaderCredentials(rawEmail)
		if !ok || subtle.ConstantTimeCompare([]byte(passwd), []byte(expected)) != 1 {
			c.String(http.StatusUnauthorized, "Error=BadAuthentication\n")
			return
		}
		token := makeGReaderAuthToken(email, expected)
		c.Data(http.StatusOK, "text/plain; charset=utf-8",
			[]byte(fmt.Sprintf("SID=%s\nLSID=null\nAuth=%s\n", token, token)))
	}
	g.POST("/accounts/ClientLogin", loginHandler)
	g.GET("/accounts/ClientLogin", loginHandler)

	auth := func(c *gin.Context) {
		rawToken := extractGoogleLoginToken(c.GetHeader("Authorization"))
		email, password, ok := verifyGReaderAuthToken(rawToken)
		if !ok {
			c.String(http.StatusUnauthorized, "Unauthorized")
			c.Abort()
			return
		}
		c.Set("greader_email", email)
		c.Set("greader_password", password)
		c.Next()
	}

	api := g.Group("/reader/api/0", auth)

	// 写操作 token
	api.GET("/token", func(c *gin.Context) {
		email := c.GetString("greader_email")
		password := c.GetString("greader_password")
		tok := greaderSign("greader-write", email, password)
		c.Data(http.StatusOK, "text/plain; charset=utf-8", []byte(tok))
	})

	// 用户信息（Reeder / Unread / ReadKit 等会请求）
	api.GET("/user-info", func(c *gin.Context) {
		email := c.GetString("greader_email")
		c.JSON(http.StatusOK, gin.H{
			"userId":        "1",
			"userName":      email,
			"userProfileId": "1",
			"userEmail":     email,
		})
	})

	// 文件夹 / 标签列表
	api.GET("/tag/list", func(c *gin.Context) {
		email := c.GetString("greader_email")
		seen := make(map[string]struct{})
		tags := []greaderTag{
			{ID: greaderStarredState},
		}
		addLabel := func(name string) {
			name = strings.TrimSpace(name)
			if name == "" {
				return
			}
			if _, ok := seen[name]; ok {
				return
			}
			seen[name] = struct{}{}
			tags = append(tags, greaderTag{
				ID:   "user/-/label/" + name,
				Type: "folder",
			})
		}
		for _, cat := range getCategories(email) {
			addLabel(cat.Name)
		}
		for _, f := range getFeeds(email) {
			addLabel(f.Categories)
		}
		c.JSON(http.StatusOK, greaderTagList{Tags: tags})
	})

	// 订阅列表
	api.GET("/subscription/list", func(c *gin.Context) {
		email := c.GetString("greader_email")
		feeds := getFeeds(email)
		subs := make([]greaderSubscription, 0, len(feeds))
		for _, f := range feeds {
			cats := []greaderCategory{}
			if f.Categories != "" {
				cats = append(cats, greaderCategory{
					ID:    "user/-/label/" + f.Categories,
					Label: f.Categories,
				})
			}
			title := f.Title
			if title == "" {
				title = f.URL
			}
			subs = append(subs, greaderSubscription{
				ID:         "feed/" + strconv.FormatInt(f.ID, 10),
				Title:      title,
				Categories: cats,
				URL:        f.URL,
				HTMLURL:    feedOriginURL(f.URL),
				IconURL:    "",
			})
		}
		c.JSON(http.StatusOK, greaderSubscriptionList{Subscriptions: subs})
	})

	// 未读计数
	api.GET("/unread-count", func(c *gin.Context) {
		email := c.GetString("greader_email")
		counts := getUnreadCounts(email)
		total := 0
		nowUsec := strconv.FormatInt(time.Now().UnixMicro(), 10)
		items := make([]greaderUnreadCountItem, 0, len(counts)+1)
		feedIDs := make([]int64, 0, len(counts))
		for fid := range counts {
			feedIDs = append(feedIDs, fid)
		}
		sort.Slice(feedIDs, func(i, j int) bool { return feedIDs[i] < feedIDs[j] })
		for _, fid := range feedIDs {
			n := counts[fid]
			total += n
			items = append(items, greaderUnreadCountItem{
				ID:                      "feed/" + strconv.FormatInt(fid, 10),
				Count:                   n,
				NewestItemTimestampUsec: nowUsec,
			})
		}
		items = append(items, greaderUnreadCountItem{
			ID:                      greaderReadingListStream,
			Count:                   total,
			NewestItemTimestampUsec: nowUsec,
		})
		c.JSON(http.StatusOK, greaderUnreadCountResponse{
			Max:          total,
			UnreadCounts: items,
		})
	})

	// 获取文章 ID 列表（支持分页、按流过滤、按时间增量同步）
	api.GET("/stream/items/ids", func(c *gin.Context) {
		email := c.GetString("greader_email")
		stream := c.Query("s")
		exclude := c.Query("xt")
		limit, _ := strconv.Atoi(c.Query("n"))
		if limit <= 0 {
			limit = 1000
		}
		if limit > 10000 {
			limit = 10000
		}
		offset, _ := strconv.Atoi(c.Query("c"))
		if offset < 0 {
			offset = 0
		}

		q := globalDB.Model(&Article{}).
			Select("uid, feed_id, publish_at, create_at").
			Where("email = ? AND deleted = ?", email, false)

		q, ok := applyStreamFilter(q, email, stream, exclude)
		if !ok {
			c.JSON(http.StatusOK, greaderItemIDsResponse{ItemRefs: []greaderItemRef{}})
			return
		}

		if otStr := c.Query("ot"); otStr != "" {
			if ot, err := strconv.ParseInt(otStr, 10, 64); err == nil && ot > 0 {
				q = q.Where("publish_at >= ? OR create_at >= ?", ot, ot)
			}
		}
		if ntStr := c.Query("nt"); ntStr != "" {
			if nt, err := strconv.ParseInt(ntStr, 10, 64); err == nil && nt > 0 {
				q = q.Where("publish_at <= ?", nt)
			}
		}

		order := "publish_at desc, create_at desc, uid desc"
		if c.Query("r") == "o" {
			order = "publish_at asc, create_at asc, uid asc"
		}

		var rows []Article
		if err := q.Order(order).Limit(limit + 1).Offset(offset).Find(&rows).Error; err != nil {
			c.String(http.StatusInternalServerError, err.Error())
			return
		}

		continuation := ""
		if len(rows) > limit {
			rows = rows[:limit]
			continuation = strconv.Itoa(offset + limit)
		}

		globalGReaderIDs.remember(email, rows)

		refs := make([]greaderItemRef, 0, len(rows))
		for _, a := range rows {
			ts := a.CreateAt
			if ts <= 0 {
				ts = a.PublishAt
			}
			refs = append(refs, greaderItemRef{
				ID:              strconv.FormatInt(articleNumericID(a.Uid), 10),
				DirectStreamIDs: []string{"feed/" + strconv.FormatInt(a.FeedID, 10)},
				TimestampUsec:   strconv.FormatInt(ts*1000000, 10),
			})
		}

		c.JSON(http.StatusOK, greaderItemIDsResponse{
			ItemRefs:     refs,
			Continuation: continuation,
		})
	})

	// 按 ID 批量获取文章正文
	contentsHandler := func(c *gin.Context) {
		email := c.GetString("greader_email")
		rawIDs := paramValues(c, "i")
		uids := resolveGReaderUIDs(email, rawIDs)

		byUID := make(map[string]Article, len(uids))
		for start := 0; start < len(uids); start += greaderSQLChunkSize {
			end := start + greaderSQLChunkSize
			if end > len(uids) {
				end = len(uids)
			}
			var chunk []Article
			if err := globalDB.Where("email = ? AND deleted = ? AND uid IN ?", email, false, uids[start:end]).Find(&chunk).Error; err != nil {
				c.String(http.StatusInternalServerError, err.Error())
				return
			}
			for _, a := range chunk {
				byUID[a.Uid] = a
			}
		}

		feeds := userFeedMap(email)
		items := make([]greaderItem, 0, len(uids))
		for _, uid := range uids {
			if a, ok := byUID[uid]; ok {
				items = append(items, buildGReaderItem(a, feeds))
			}
		}

		c.JSON(http.StatusOK, greaderStreamContents{
			ID:      greaderReadingListStream,
			Updated: time.Now().Unix(),
			Items:   items,
		})
	}
	api.POST("/stream/items/contents", contentsHandler)
	api.GET("/stream/items/contents", contentsHandler)

	// 按流直接获取文章正文（供 Reeder / ReadKit 等使用）
	streamContentsHandler := func(c *gin.Context) {
		email := c.GetString("greader_email")
		stream := strings.TrimPrefix(c.Param("stream"), "/")
		if decoded, err := url.PathUnescape(stream); err == nil {
			stream = decoded
		}
		if stream == "" {
			stream = greaderReadingListStream
		}
		exclude := c.Query("xt")
		limit, _ := strconv.Atoi(c.Query("n"))
		if limit <= 0 {
			limit = 50
		}
		if limit > 1000 {
			limit = 1000
		}
		offset, _ := strconv.Atoi(c.Query("c"))
		if offset < 0 {
			offset = 0
		}

		q := globalDB.Model(&Article{}).Where("email = ? AND deleted = ?", email, false)
		q, ok := applyStreamFilter(q, email, stream, exclude)
		if !ok {
			c.JSON(http.StatusOK, greaderStreamContents{
				ID:      stream,
				Updated: time.Now().Unix(),
				Items:   []greaderItem{},
			})
			return
		}
		if otStr := c.Query("ot"); otStr != "" {
			if ot, err := strconv.ParseInt(otStr, 10, 64); err == nil && ot > 0 {
				q = q.Where("publish_at >= ? OR create_at >= ?", ot, ot)
			}
		}
		if ntStr := c.Query("nt"); ntStr != "" {
			if nt, err := strconv.ParseInt(ntStr, 10, 64); err == nil && nt > 0 {
				q = q.Where("publish_at <= ?", nt)
			}
		}

		order := "publish_at desc, create_at desc, uid desc"
		if c.Query("r") == "o" {
			order = "publish_at asc, create_at asc, uid asc"
		}

		var rows []Article
		if err := q.Order(order).Limit(limit + 1).Offset(offset).Find(&rows).Error; err != nil {
			c.String(http.StatusInternalServerError, err.Error())
			return
		}
		continuation := ""
		if len(rows) > limit {
			rows = rows[:limit]
			continuation = strconv.Itoa(offset + limit)
		}
		globalGReaderIDs.remember(email, rows)

		feeds := userFeedMap(email)
		items := make([]greaderItem, 0, len(rows))
		for _, a := range rows {
			items = append(items, buildGReaderItem(a, feeds))
		}
		c.JSON(http.StatusOK, greaderStreamContents{
			ID:           stream,
			Updated:      time.Now().Unix(),
			Items:        items,
			Continuation: continuation,
		})
	}
	api.GET("/stream/contents", streamContentsHandler)
	api.GET("/stream/contents/*stream", streamContentsHandler)

	// 批量修改文章已读 / 收藏状态
	api.POST("/edit-tag", func(c *gin.Context) {
		email := c.GetString("greader_email")
		rawIDs := paramValues(c, "i")
		adds := paramValues(c, "a")
		removes := paramValues(c, "r")

		updates := map[string]interface{}{}
		for _, tag := range adds {
			if isReadState(tag) {
				updates["read"] = true
			} else if isStarredState(tag) {
				updates["favorite"] = true
			}
		}
		for _, tag := range removes {
			if isReadState(tag) {
				updates["read"] = false
			} else if isStarredState(tag) {
				updates["favorite"] = false
			}
		}

		if len(updates) > 0 && len(rawIDs) > 0 {
			uids := resolveGReaderUIDs(email, rawIDs)
			for start := 0; start < len(uids); start += greaderSQLChunkSize {
				end := start + greaderSQLChunkSize
				if end > len(uids) {
					end = len(uids)
				}
				if err := globalDB.Model(&Article{}).
					Where("email = ? AND uid IN ?", email, uids[start:end]).
					Updates(updates).Error; err != nil {
					c.String(http.StatusInternalServerError, err.Error())
					return
				}
			}
		}

		c.Data(http.StatusOK, "text/plain; charset=utf-8", []byte("OK"))
	})

	// 全部标为已读
	api.POST("/mark-all-as-read", func(c *gin.Context) {
		email := c.GetString("greader_email")
		stream := paramFirst(c, "s")
		tsStr := paramFirst(c, "ts")

		q := globalDB.Model(&Article{}).Where("email = ? AND read = ?", email, false)
		q, ok := applyStreamFilter(q, email, stream, "")
		if ok {
			if tsStr != "" {
				if ts, err := strconv.ParseInt(tsStr, 10, 64); err == nil && ts > 0 {
					if ts > 1_000_000_000_000 {
						ts = ts / 1_000_000
					}
					q = q.Where("publish_at <= ?", ts)
				}
			}
			if err := q.Update("read", true).Error; err != nil {
				c.String(http.StatusInternalServerError, err.Error())
				return
			}
		}
		c.Data(http.StatusOK, "text/plain; charset=utf-8", []byte("OK"))
	})

	// 快速订阅
	api.POST("/subscription/quickadd", func(c *gin.Context) {
		email := c.GetString("greader_email")
		feedURL := strings.TrimSpace(strings.TrimPrefix(paramFirst(c, "quickadd"), "feed/"))
		if feedURL == "" {
			c.JSON(http.StatusOK, gin.H{"numResults": 0, "error": "Missing feed URL"})
			return
		}

		var existing Feed
		if err := globalDB.Where("email = ? AND url = ?", email, feedURL).First(&existing).Error; err == nil && existing.ID != 0 {
			c.JSON(http.StatusOK, gin.H{
				"query":      feedURL,
				"numResults": 1,
				"streamId":   "feed/" + strconv.FormatInt(existing.ID, 10),
			})
			return
		}

		feedID, err := addFeedAndCreateArticles(feedURL, email)
		if err != nil {
			c.JSON(http.StatusOK, gin.H{"numResults": 0, "error": err.Error()})
			return
		}

		c.JSON(http.StatusOK, gin.H{
			"query":      feedURL,
			"numResults": 1,
			"streamId":   "feed/" + strconv.FormatInt(feedID, 10),
		})
	})

	// 编辑 / 取消订阅 / 调整分组
	api.POST("/subscription/edit", func(c *gin.Context) {
		email := c.GetString("greader_email")
		action := paramFirst(c, "ac")
		streamID := paramFirst(c, "s")
		title := strings.TrimSpace(paramFirst(c, "t"))
		addLabel := extractLabelName(paramFirst(c, "a"))
		removeLabel := extractLabelName(paramFirst(c, "r"))

		switch action {
		case "unsubscribe":
			if feed := resolveGReaderFeed(email, streamID); feed != nil {
				deleteFeed(email, strconv.FormatInt(feed.ID, 10))
			}

		case "subscribe":
			feed := resolveGReaderFeed(email, streamID)
			if feed == nil {
				feedURL := strings.TrimSpace(strings.TrimPrefix(streamID, "feed/"))
				if feedURL != "" {
					if id, err := addFeedAndCreateArticles(feedURL, email); err == nil {
						feed = getFeed(strconv.FormatInt(id, 10), email)
					} else {
						c.String(http.StatusBadRequest, err.Error())
						return
					}
				}
			}
			if feed != nil && feed.ID != 0 {
				if title != "" {
					globalDB.Model(&Feed{}).Where("email = ? AND id = ?", email, feed.ID).Update("title", title)
				}
				if addLabel != "" {
					ensureCategoryForUser(email, addLabel)
					_ = updateFeedCategory(email, strconv.FormatInt(feed.ID, 10), addLabel)
				}
			}

		case "edit":
			feed := resolveGReaderFeed(email, streamID)
			if feed != nil && feed.ID != 0 {
				idStr := strconv.FormatInt(feed.ID, 10)
				if title != "" {
					globalDB.Model(&Feed{}).Where("email = ? AND id = ?", email, feed.ID).Update("title", title)
				}
				if addLabel != "" {
					ensureCategoryForUser(email, addLabel)
					_ = updateFeedCategory(email, idStr, addLabel)
				} else if removeLabel != "" && feed.Categories == removeLabel {
					_ = updateFeedCategory(email, idStr, "")
				}
			}
		}

		c.Data(http.StatusOK, "text/plain; charset=utf-8", []byte("OK"))
	})

	// 重命名文件夹
	api.POST("/rename-tag", func(c *gin.Context) {
		email := c.GetString("greader_email")
		oldName := extractLabelName(paramFirst(c, "s"))
		newName := extractLabelName(paramFirst(c, "dest"))
		if oldName != "" && newName != "" && oldName != newName {
			var affected []Feed
			globalDB.Where("email = ? AND categories = ?", email, oldName).Find(&affected)
			ensureCategoryForUser(email, newName)
			globalDB.Model(&Feed{}).Where("email = ? AND categories = ?", email, oldName).Update("categories", newName)
			for _, f := range affected {
				GlobalMemoryCache.Delete(SceneFeedMeta, f.ID)
			}
			_ = deleteCategory(email, oldName)
		}
		c.Data(http.StatusOK, "text/plain; charset=utf-8", []byte("OK"))
	})

	// 删除文件夹
	api.POST("/disable-tag", func(c *gin.Context) {
		email := c.GetString("greader_email")
		name := extractLabelName(paramFirst(c, "s"))
		if name != "" {
			var affected []Feed
			globalDB.Where("email = ? AND categories = ?", email, name).Find(&affected)
			globalDB.Model(&Feed{}).Where("email = ? AND categories = ?", email, name).Update("categories", "")
			for _, f := range affected {
				GlobalMemoryCache.Delete(SceneFeedMeta, f.ID)
			}
			_ = deleteCategory(email, name)
		}
		c.Data(http.StatusOK, "text/plain; charset=utf-8", []byte("OK"))
	})

	// OPML 导入
	api.POST("/subscription/import", func(c *gin.Context) {
		email := c.GetString("greader_email")
		body, err := io.ReadAll(c.Request.Body)
		if err != nil {
			c.String(http.StatusBadRequest, err.Error())
			return
		}
		opml, err := parseOPML(body)
		if err != nil {
			c.String(http.StatusBadRequest, err.Error())
			return
		}
		for _, outline := range opml.Body.Outlines {
			if len(outline.Outlines) != 0 {
				folder := strings.TrimSpace(outline.Text)
				if folder != "" {
					ensureCategoryForUser(email, folder)
				}
				for _, sub := range outline.Outlines {
					if sub.Type != "rss" || sub.XMLURL == "" {
						continue
					}
					if id, err := getSetFeed(sub.XMLURL, email, sub.Text, 0); err == nil && folder != "" {
						_ = updateFeedCategory(email, strconv.FormatInt(id, 10), folder)
					}
				}
			}
			if outline.Type == "rss" && outline.XMLURL != "" {
				_, _ = getSetFeed(outline.XMLURL, email, outline.Text, 0)
			}
		}
		c.Data(http.StatusOK, "text/plain; charset=utf-8", []byte("OK"))
	})
}
