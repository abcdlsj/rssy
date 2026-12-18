package internal

import (
	"crypto/sha1"
	"encoding/hex"
	"html"
	"math"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// AffinityWeight stores a single decayed user preference weight in SQLite.
// Kind is one of "source", "tag", or "kw".
type AffinityWeight struct {
	ID        uint    `gorm:"primaryKey"`
	Email     string  `gorm:"column:email;uniqueIndex:idx_affinity_ekey"`
	Kind      string  `gorm:"column:kind;uniqueIndex:idx_affinity_ekey"`
	Key       string  `gorm:"column:key;uniqueIndex:idx_affinity_ekey"`
	Weight    float64 `gorm:"column:weight"`
	UpdatedAt int64   `gorm:"column:updated_at"`
}

// BuzzingFeedback stores explicit per-item user actions on Buzzing posts.
type BuzzingFeedback struct {
	ID        uint   `gorm:"primaryKey"`
	Email     string `gorm:"column:email;uniqueIndex:idx_buzfb_eitem"`
	ItemID    string `gorm:"column:item_id;uniqueIndex:idx_buzfb_eitem"`
	Action    string `gorm:"column:action"` // "like", "dismiss", "open"
	UpdatedAt int64  `gorm:"column:updated_at"`
}

// BuzzingPost is the normalized stream item rendered in stream.html.
type BuzzingPost struct {
	ID          string
	SourceID    string
	SourceTitle string
	Title       string
	OrigTitle   string
	Snippet     string
	URL         string
	DiscussURL  string
	Author      string
	Category    string
	Tags        []string
	TagsCSV     string
	Image       string
	Score       int
	NumComments int
	PublishedAt int64
	AgeHours    float64
	GroupRank   int
	Liked       bool
	Dismissed   bool
	HotScore    float64
	RecScore    float64
}

// BuzzingSource is a sidebar source filter entry.
type BuzzingSource struct {
	ID    string
	Title string
	Count int
}

// UserProfile holds decayed sparse preference weights for ranking.
type UserProfile struct {
	Source map[string]float64
	Tag    map[string]float64
	KW     map[string]float64
}

type BuzzingFeedbackRequest struct {
	ItemID   string
	Action   string // "like", "unlike", "dismiss", "undo_dismiss", "open"
	Source   string
	Category string
	Tags     string
	Title    string
}

const affinityHalfLifeDays = 14.0

var (
	recommendTablesOnce sync.Once
	coldStartMu         sync.RWMutex
	coldStartCache      = map[string]coldStartEntry{}
	buzHTMLTagRe        = regexp.MustCompile(`<[^>]+>`)
)

type coldStartEntry struct {
	kw        map[string]float64
	tag       map[string]float64
	expiresAt time.Time
}

func ensureRecommendTables() {
	recommendTablesOnce.Do(func() {
		if globalDB == nil {
			return
		}
		_ = globalDB.AutoMigrate(&AffinityWeight{}, &BuzzingFeedback{})
	})
}

func newUserProfile() *UserProfile {
	return &UserProfile{
		Source: make(map[string]float64),
		Tag:    make(map[string]float64),
		KW:     make(map[string]float64),
	}
}

func decayFactor(updatedAt int64, now time.Time) float64 {
	if updatedAt <= 0 {
		return 1.0
	}
	ageDays := now.Sub(time.Unix(updatedAt, 0)).Hours() / 24.0
	if ageDays <= 0 {
		return 1.0
	}
	return math.Pow(0.5, ageDays/affinityHalfLifeDays)
}

func loadUserProfile(email string) *UserProfile {
	ensureRecommendTables()
	p := newUserProfile()
	if globalDB == nil || email == "" {
		return p
	}

	now := time.Now()
	var rows []AffinityWeight
	if err := globalDB.Where("email = ?", email).Find(&rows).Error; err == nil {
		for _, r := range rows {
			w := r.Weight * decayFactor(r.UpdatedAt, now)
			if math.Abs(w) < 0.01 {
				continue
			}
			switch r.Kind {
			case "source":
				p.Source[r.Key] += w
			case "tag":
				p.Tag[r.Key] += w
			case "kw":
				p.KW[r.Key] += w
			}
		}
	}

	// Fold in cold-start implicit profile from user's Following subscriptions, stars & reads.
	csKW, csTag := loadColdStartSignals(email)
	for k, v := range csKW {
		p.KW[k] += v
	}
	for k, v := range csTag {
		p.Tag[k] += v
	}

	return p
}

func loadColdStartSignals(email string) (map[string]float64, map[string]float64) {
	now := time.Now()
	coldStartMu.RLock()
	if entry, ok := coldStartCache[email]; ok && now.Before(entry.expiresAt) {
		coldStartMu.RUnlock()
		return entry.kw, entry.tag
	}
	coldStartMu.RUnlock()

	kw := make(map[string]float64)
	tag := make(map[string]float64)
	if globalDB == nil {
		return kw, tag
	}

	// 1. Subscribed feeds (title + category, extra weight for highlighted feeds)
	var feeds []Feed
	if err := globalDB.Where("email = ?", email).Find(&feeds).Error; err == nil {
		for _, f := range feeds {
			w := 0.35
			if f.Highlight {
				w = 0.85
			}
			for _, tok := range extractKeywords(f.Title) {
				kw[tok] += w
			}
			for _, c := range strings.Split(f.Categories, ",") {
				c = strings.ToLower(strings.TrimSpace(c))
				if c != "" {
					tag[c] += w * 1.2
				}
			}
		}
	}

	// 2. Recent starred articles (strong positive interest)
	var starred []Article
	if err := globalDB.Where("email = ? AND favorite = ?", email, true).Order("publish_at desc").Limit(60).Find(&starred).Error; err == nil {
		for _, a := range starred {
			for _, tok := range extractKeywords(a.Title) {
				kw[tok] += 0.9
			}
		}
	}

	// 3. Recent read articles (mild positive interest)
	var read []Article
	if err := globalDB.Where("email = ? AND read = ? AND deleted = ?", email, true, false).Order("publish_at desc").Limit(80).Find(&read).Error; err == nil {
		for _, a := range read {
			for _, tok := range extractKeywords(a.Title) {
				kw[tok] += 0.25
			}
		}
	}

	// Clamp individual cold-start weights so explicit Buzzing feedback still dominates cleanly.
	for k, v := range kw {
		if v > 4.0 {
			kw[k] = 4.0
		}
	}
	for k, v := range tag {
		if v > 4.0 {
			tag[k] = 4.0
		}
	}

	coldStartMu.Lock()
	coldStartCache[email] = coldStartEntry{kw: kw, tag: tag, expiresAt: now.Add(5 * time.Minute)}
	coldStartMu.Unlock()
	return kw, tag
}

func loadBuzzingFeedbackMap(email string) map[string]string {
	ensureRecommendTables()
	out := make(map[string]string)
	if globalDB == nil || email == "" {
		return out
	}
	var rows []BuzzingFeedback
	if err := globalDB.Where("email = ?", email).Find(&rows).Error; err == nil {
		for _, r := range rows {
			out[r.ItemID] = r.Action
		}
	}
	return out
}

func recordBuzzingFeedback(email string, req BuzzingFeedbackRequest) (liked bool, dismissed bool, err error) {
	ensureRecommendTables()
	if globalDB == nil || email == "" || req.ItemID == "" {
		return false, false, nil
	}

	now := time.Now()
	nowUnix := now.Unix()

	var srcDelta, tagDelta, kwDelta float64
	var fbAction string
	deleteFB := false

	switch req.Action {
	case "like":
		srcDelta, tagDelta, kwDelta = 1.2, 1.5, 1.0
		fbAction = "like"
		liked = true
	case "unlike":
		srcDelta, tagDelta, kwDelta = -1.2, -1.5, -1.0
		deleteFB = true
	case "dismiss":
		srcDelta, tagDelta, kwDelta = -1.0, -1.2, -0.9
		fbAction = "dismiss"
		dismissed = true
	case "undo_dismiss":
		srcDelta, tagDelta, kwDelta = 1.0, 1.2, 0.9
		deleteFB = true
	case "open":
		srcDelta, tagDelta, kwDelta = 0.4, 0.5, 0.3
		fbAction = "open"
	default:
		return false, false, nil
	}

	err = globalDB.Transaction(func(tx *gorm.DB) error {
		if deleteFB {
			if err := tx.Where("email = ? AND item_id = ?", email, req.ItemID).Delete(&BuzzingFeedback{}).Error; err != nil {
				return err
			}
		} else if req.Action != "open" {
			fb := BuzzingFeedback{
				Email:     email,
				ItemID:    req.ItemID,
				Action:    fbAction,
				UpdatedAt: nowUnix,
			}
			if err := tx.Clauses(clause.OnConflict{
				Columns:   []clause.Column{{Name: "email"}, {Name: "item_id"}},
				DoUpdates: clause.AssignmentColumns([]string{"action", "updated_at"}),
			}).Create(&fb).Error; err != nil {
				return err
			}
		}

		if s := strings.ToLower(strings.TrimSpace(req.Source)); s != "" {
			if err := upsertAffinity(tx, email, "source", s, srcDelta, now); err != nil {
				return err
			}
		}

		tagSet := map[string]struct{}{}
		if c := strings.ToLower(strings.TrimSpace(req.Category)); c != "" {
			tagSet[c] = struct{}{}
		}
		for _, t := range strings.Split(req.Tags, ",") {
			if t = strings.ToLower(strings.TrimSpace(t)); t != "" {
				tagSet[t] = struct{}{}
			}
		}
		for t := range tagSet {
			if err := upsertAffinity(tx, email, "tag", t, tagDelta, now); err != nil {
				return err
			}
		}

		for _, tok := range extractKeywords(req.Title) {
			if err := upsertAffinity(tx, email, "kw", tok, kwDelta, now); err != nil {
				return err
			}
		}
		return nil
	})
	return liked, dismissed, err
}

func upsertAffinity(tx *gorm.DB, email, kind, key string, delta float64, now time.Time) error {
	var row AffinityWeight
	err := tx.Where("email = ? AND kind = ? AND key = ?", email, kind, key).First(&row).Error
	if err == gorm.ErrRecordNotFound {
		row = AffinityWeight{
			Email:     email,
			Kind:      kind,
			Key:       key,
			Weight:    clampFloat(delta, -10, 10),
			UpdatedAt: now.Unix(),
		}
		return tx.Create(&row).Error
	}
	if err != nil {
		return err
	}
	decayed := row.Weight * decayFactor(row.UpdatedAt, now)
	row.Weight = clampFloat(decayed+delta, -10, 10)
	row.UpdatedAt = now.Unix()
	return tx.Save(&row).Error
}

func flattenBuzzingFeed(feed BuzzingFeed, now time.Time) []BuzzingPost {
	seen := make(map[string]struct{})
	var posts []BuzzingPost

	for _, g := range feed.Groups {
		sourceID := strings.ToLower(strings.TrimSpace(g.SiteIdentifier))
		if sourceID == "" {
			sourceID = strings.ToLower(strings.TrimSpace(g.Title))
		}
		sourceTitle := strings.TrimSpace(g.Title)
		if sourceTitle == "" {
			sourceTitle = sourceID
		}

		for idx, it := range g.Items {
			primaryURL := strings.TrimSpace(it.URL)
			discussURL := ""
			if len(it.Links) > 0 && strings.TrimSpace(it.Links[0].URL) != "" {
				orig := strings.TrimSpace(it.Links[0].URL)
				if orig != primaryURL {
					discussURL = primaryURL
					primaryURL = orig
				}
			}
			if primaryURL == "" {
				continue
			}

			id := strings.TrimSpace(it.ID)
			if id == "" {
				h := sha1.Sum([]byte(sourceID + "|" + primaryURL + "|" + it.Title))
				id = hex.EncodeToString(h[:8])
			}
			if _, dup := seen[id]; dup {
				continue
			}
			seen[id] = struct{}{}

			// Headline: prefer Chinese summary/translation, keep original English title as quiet subtitle.
			displayTitle := strings.TrimSpace(it.Translations.ZhHans.Title)
			if displayTitle == "" {
				displayTitle = strings.TrimSpace(it.Summary)
			}
			origTitle := strings.TrimSpace(it.Title)
			if displayTitle == "" {
				displayTitle = origTitle
				origTitle = ""
			} else if strings.EqualFold(displayTitle, origTitle) {
				origTitle = ""
			}
			if displayTitle == "" {
				continue
			}

			snippet := cleanBuzzingSnippet(it.ContentText, it.LiteContentHTML, displayTitle, origTitle)

			pubTime := parseBuzzingTime(it.OriginalPublished, it.DatePublished, now)
			ageHours := now.Sub(pubTime).Hours()
			if ageHours < 0 {
				ageHours = 0
			}

			author := strings.TrimSpace(it.Author.Name)
			if author == "" && len(it.Authors) > 0 {
				author = strings.TrimSpace(it.Authors[0].Name)
			}

			tags := make([]string, 0, len(it.Tags))
			for _, t := range it.Tags {
				t = strings.TrimSpace(t)
				if t != "" {
					tags = append(tags, t)
				}
			}

			rank := it.Order
			if rank <= 0 {
				rank = idx + 1
			}

			posts = append(posts, BuzzingPost{
				ID:          id,
				SourceID:    sourceID,
				SourceTitle: sourceTitle,
				Title:       displayTitle,
				OrigTitle:   origTitle,
				Snippet:     snippet,
				URL:         primaryURL,
				DiscussURL:  discussURL,
				Author:      author,
				Category:    strings.TrimSpace(it.Category),
				Tags:        tags,
				TagsCSV:     strings.Join(tags, ","),
				Image:       strings.TrimSpace(it.Image),
				Score:       it.Score,
				NumComments: it.NumComments,
				PublishedAt: pubTime.Unix(),
				AgeHours:    ageHours,
				GroupRank:   rank,
			})
		}
	}
	return posts
}

func cleanBuzzingSnippet(contentText, liteHTML, title, origTitle string) string {
	raw := strings.TrimSpace(contentText)
	if raw == "" && strings.TrimSpace(liteHTML) != "" {
		raw = buzHTMLTagRe.ReplaceAllString(liteHTML, " ")
		raw = html.UnescapeString(raw)
	}
	raw = strings.Join(strings.Fields(raw), " ")
	if raw == "" || strings.EqualFold(raw, title) || strings.EqualFold(raw, origTitle) {
		return ""
	}
	runes := []rune(raw)
	if len(runes) > 220 {
		return strings.TrimSpace(string(runes[:220])) + "…"
	}
	return raw
}

func parseBuzzingTime(orig, pub string, fallback time.Time) time.Time {
	for _, s := range []string{orig, pub} {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
			return t
		}
		if t, err := time.Parse(time.RFC3339, s); err == nil {
			return t
		}
	}
	return fallback
}

// rankBuzzingPosts scores and orders posts according to mode ("foryou", "hot", "latest").
func rankBuzzingPosts(posts []BuzzingPost, profile *UserProfile, feedback map[string]string, mode string) []BuzzingPost {
	if len(posts) == 0 {
		return nil
	}
	if profile == nil {
		profile = newUserProfile()
	}

	// Copy and annotate feedback + base hotness.
	items := make([]BuzzingPost, 0, len(posts))
	maxHot := 0.0
	for _, p := range posts {
		if fb, ok := feedback[p.ID]; ok {
			if fb == "like" {
				p.Liked = true
			} else if fb == "dismiss" {
				p.Dismissed = true
			}
		}
		if p.Dismissed && mode == "foryou" {
			continue
		}
		p.HotScore = computeHotScore(p)
		if p.HotScore > maxHot {
			maxHot = p.HotScore
		}
		items = append(items, p)
	}
	if len(items) == 0 {
		return nil
	}
	if maxHot <= 0 {
		maxHot = 1.0
	}

	switch mode {
	case "latest":
		sort.SliceStable(items, func(i, j int) bool {
			if items[i].PublishedAt != items[j].PublishedAt {
				return items[i].PublishedAt > items[j].PublishedAt
			}
			return items[i].HotScore > items[j].HotScore
		})
		return items

	case "hot":
		sort.SliceStable(items, func(i, j int) bool {
			if items[i].HotScore != items[j].HotScore {
				return items[i].HotScore > items[j].HotScore
			}
			return items[i].PublishedAt > items[j].PublishedAt
		})
		return items
	}

	// Default: "foryou" = hotness + sparse affinity + light exploration + source-decay diversity.
	for i := range items {
		hotNorm := items[i].HotScore / maxHot
		aff := computeAffinityScore(items[i], profile) // in [-1, 1]
		affNorm := (aff + 1.0) / 2.0                   // map to [0, 1]

		// UCB-style light exploration (~15% budget) for under-explored sources.
		explore := 0.0
		if math.Abs(profile.Source[items[i].SourceID]) < 0.5 {
			explore = 0.12 * hotNorm
		}

		items[i].RecScore = 0.52*hotNorm + 0.48*affNorm + explore
	}

	return diversifyBySource(items, 0.78)
}

func computeHotScore(p BuzzingPost) float64 {
	var engagement float64
	if p.Score > 0 || p.NumComments > 0 {
		engagement = float64(p.Score + 2*p.NumComments)
	} else {
		// Rank-based fallback so scoreless editorial sources compete fairly.
		engagement = math.Max(5, 60-4*float64(p.GroupRank))
	}
	return math.Log10(math.Max(1, engagement)+1) / math.Pow(p.AgeHours+2.0, 1.35)
}

func computeAffinityScore(p BuzzingPost, profile *UserProfile) float64 {
	srcScore := math.Tanh(profile.Source[p.SourceID] / 3.0)

	var tagSum float64
	var tagN int
	if c := strings.ToLower(p.Category); c != "" {
		if w, ok := profile.Tag[c]; ok {
			tagSum += w
			tagN++
		}
	}
	for _, t := range p.Tags {
		if w, ok := profile.Tag[strings.ToLower(t)]; ok {
			tagSum += w
			tagN++
		}
	}
	tagScore := 0.0
	if tagN > 0 {
		tagScore = math.Tanh((tagSum / float64(tagN)) / 3.0)
	}

	toks := extractKeywords(p.Title + " " + p.OrigTitle)
	var kwSum float64
	var kwHits int
	for _, tok := range toks {
		if w, ok := profile.KW[tok]; ok {
			kwSum += w
			kwHits++
		}
	}
	kwScore := 0.0
	if kwHits > 0 {
		// Scale by average hit weight with gentle saturation.
		kwScore = math.Tanh((kwSum / math.Sqrt(float64(kwHits))) / 2.5)
	}

	return clampFloat(0.35*srcScore+0.25*tagScore+0.40*kwScore, -1.0, 1.0)
}

// diversifyBySource greedily selects the highest effective-score item while
// applying decay^k to repeated appearances of the same source.
func diversifyBySource(items []BuzzingPost, decay float64) []BuzzingPost {
	remaining := make([]BuzzingPost, len(items))
	copy(remaining, items)
	out := make([]BuzzingPost, 0, len(items))
	counts := make(map[string]int)

	for len(remaining) > 0 {
		bestIdx := 0
		bestVal := -1e9
		for i, it := range remaining {
			val := it.RecScore * math.Pow(decay, float64(counts[it.SourceID]))
			if val > bestVal {
				bestVal = val
				bestIdx = i
			}
		}
		picked := remaining[bestIdx]
		out = append(out, picked)
		counts[picked.SourceID]++
		remaining = append(remaining[:bestIdx], remaining[bestIdx+1:]...)
	}
	return out
}

func collectBuzzingSources(posts []BuzzingPost) []BuzzingSource {
	order := make([]string, 0)
	byID := make(map[string]*BuzzingSource)
	for _, p := range posts {
		s, ok := byID[p.SourceID]
		if !ok {
			s = &BuzzingSource{ID: p.SourceID, Title: p.SourceTitle}
			byID[p.SourceID] = s
			order = append(order, p.SourceID)
		}
		s.Count++
	}
	out := make([]BuzzingSource, 0, len(order))
	for _, id := range order {
		out = append(out, *byID[id])
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].Title < out[j].Title
	})
	return out
}

var enStopwords = map[string]struct{}{
	"the": {}, "and": {}, "for": {}, "with": {}, "that": {}, "this": {}, "from": {},
	"are": {}, "was": {}, "were": {}, "you": {}, "your": {}, "how": {}, "why": {},
	"what": {}, "when": {}, "into": {}, "over": {}, "about": {}, "have": {}, "has": {},
	"can": {}, "not": {}, "but": {}, "all": {}, "its": {}, "our": {}, "out": {},
	"new": {}, "use": {}, "using": {}, "show": {}, "ask": {}, "after": {}, "more": {},
}

var cjkStopRunes = map[rune]struct{}{
	'的': {}, '了': {}, '在': {}, '是': {}, '和': {}, '与': {}, '为': {}, '中': {},
	'上': {}, '下': {}, '有': {}, '不': {}, '这': {}, '那': {}, '我': {}, '你': {},
	'他': {}, '就': {}, '都': {}, '也': {}, '很': {}, '到': {}, '说': {}, '要': {},
	'去': {}, '会': {}, '着': {}, '没': {}, '看': {}, '好': {}, '自': {}, '己': {},
	'把': {}, '被': {}, '让': {}, '用': {}, '对': {}, '而': {}, '及': {}, '或': {},
}

// extractKeywords extracts deduplicated ASCII words and CJK 2-grams.
func extractKeywords(text string) []string {
	seen := make(map[string]struct{})
	var out []string
	add := func(tok string) {
		if _, ok := seen[tok]; ok {
			return
		}
		seen[tok] = struct{}{}
		out = append(out, tok)
	}

	var asciiBuf strings.Builder
	var hanBuf []rune
	flushASCII := func() {
		if asciiBuf.Len() == 0 {
			return
		}
		tok := strings.Trim(strings.ToLower(asciiBuf.String()), ".-")
		asciiBuf.Reset()
		if len(tok) < 2 {
			return
		}
		if _, stop := enStopwords[tok]; stop {
			return
		}
		add(tok)
	}
	flushHan := func() {
		if len(hanBuf) < 2 {
			hanBuf = hanBuf[:0]
			return
		}
		for i := 0; i < len(hanBuf)-1; i++ {
			a, b := hanBuf[i], hanBuf[i+1]
			_, sa := cjkStopRunes[a]
			_, sb := cjkStopRunes[b]
			if sa && sb {
				continue
			}
			add(string([]rune{a, b}))
		}
		hanBuf = hanBuf[:0]
	}

	for _, r := range text {
		switch {
		case unicode.Is(unicode.Han, r):
			flushASCII()
			hanBuf = append(hanBuf, r)
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '+' || r == '#' || r == '-':
			flushHan()
			asciiBuf.WriteRune(r)
		default:
			flushASCII()
			flushHan()
		}
	}
	flushASCII()
	flushHan()
	return out
}

func clampFloat(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
