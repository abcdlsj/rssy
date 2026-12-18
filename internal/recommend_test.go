package internal

import (
	"testing"
	"time"
)

func TestExtractKeywords(t *testing.T) {
	got := extractKeywords("SQLite 3.50 with WAL for 个人情报流和设计")
	has := func(want string) bool {
		for _, tok := range got {
			if tok == want {
				return true
			}
		}
		return false
	}

	if !has("sqlite") || !has("wal") {
		t.Fatalf("expected ascii tokens sqlite & wal, got %v", got)
	}
	if has("with") || has("for") {
		t.Fatalf("expected stopwords filtered, got %v", got)
	}
	if !has("个人") || !has("情报") || !has("设计") {
		t.Fatalf("expected CJK 2-grams, got %v", got)
	}
}

func TestRankBuzzingPostsModes(t *testing.T) {
	now := time.Now()
	posts := []BuzzingPost{
		{
			ID:          "p-hn-1",
			SourceID:    "hn",
			SourceTitle: "Hacker News",
			Title:       "SQLite WAL architecture deep dive",
			Category:    "Tech",
			Tags:        []string{"sqlite"},
			Score:       500,
			NumComments: 150,
			PublishedAt: now.Add(-2 * time.Hour).Unix(),
			AgeHours:    2,
		},
		{
			ID:          "p-hn-2",
			SourceID:    "hn",
			SourceTitle: "Hacker News",
			Title:       "Another generic crypto debate",
			Category:    "Finance",
			Tags:        []string{"crypto"},
			Score:       480,
			NumComments: 120,
			PublishedAt: now.Add(-1 * time.Hour).Unix(),
			AgeHours:    1,
		},
		{
			ID:          "p-gh-1",
			SourceID:    "github",
			SourceTitle: "GitHub Trending",
			Title:       "Minimalist Go SQLite personal reader",
			Category:    "Tech",
			Tags:        []string{"go", "sqlite"},
			Score:       220,
			NumComments: 25,
			PublishedAt: now.Add(-3 * time.Hour).Unix(),
			AgeHours:    3,
		},
		{
			ID:          "p-dismissed",
			SourceID:    "reddit",
			SourceTitle: "Reddit",
			Title:       "Dismissed post",
			Score:       999,
			NumComments: 500,
			PublishedAt: now.Add(-30 * time.Minute).Unix(),
			AgeHours:    0.5,
		},
	}

	// Latest mode orders by PublishedAt descending.
	latest := rankBuzzingPosts(posts, nil, nil, "latest")
	if latest[0].ID != "p-dismissed" || latest[1].ID != "p-hn-2" {
		t.Fatalf("latest ordering wrong: got %s, %s", latest[0].ID, latest[1].ID)
	}

	// For You excludes dismissed items and lifts user-preferred source/keywords.
	profile := newUserProfile()
	profile.Source["github"] = 4.0
	profile.KW["sqlite"] = 3.5
	profile.KW["go"] = 3.0
	profile.Tag["tech"] = 3.0
	profile.KW["crypto"] = -4.0

	fb := map[string]string{"p-dismissed": "dismiss"}
	forYou := rankBuzzingPosts(posts, profile, fb, "foryou")
	if len(forYou) != 3 {
		t.Fatalf("expected dismissed item excluded in foryou, got %d items", len(forYou))
	}
	if forYou[0].ID != "p-gh-1" && forYou[0].ID != "p-hn-1" {
		t.Fatalf("expected sqlite/tech item at top of foryou, got %s", forYou[0].ID)
	}
	if forYou[len(forYou)-1].ID != "p-hn-2" {
		t.Fatalf("expected negatively weighted crypto item at bottom, got %s", forYou[len(forYou)-1].ID)
	}
}

func TestDiversifyBySource(t *testing.T) {
	items := []BuzzingPost{
		{ID: "hn1", SourceID: "hn", RecScore: 1.00},
		{ID: "hn2", SourceID: "hn", RecScore: 0.95},
		{ID: "hn3", SourceID: "hn", RecScore: 0.90},
		{ID: "gh1", SourceID: "github", RecScore: 0.88},
	}
	out := diversifyBySource(items, 0.78)
	if out[0].ID != "hn1" || out[1].ID != "gh1" {
		t.Fatalf("expected source decay to interleave github into slot 2, got %s, %s", out[0].ID, out[1].ID)
	}
}

func TestRecordBuzzingFeedbackRoundTrip(t *testing.T) {
	email := "recsys-test@example.com"
	req := BuzzingFeedbackRequest{
		ItemID:   "item-rt-1",
		Action:   "like",
		Source:   "github",
		Category: "Tech",
		Tags:     "go,sqlite",
		Title:    "SQLite WAL personal engine",
	}
	liked, dismissed, err := recordBuzzingFeedback(email, req)
	if err != nil || !liked || dismissed {
		t.Fatalf("like failed: liked=%v dismissed=%v err=%v", liked, dismissed, err)
	}

	fb := loadBuzzingFeedbackMap(email)
	if fb["item-rt-1"] != "like" {
		t.Fatalf("expected persisted like feedback, got %q", fb["item-rt-1"])
	}

	prof := loadUserProfile(email)
	if prof.Source["github"] <= 0 || prof.Tag["sqlite"] <= 0 || prof.KW["sqlite"] <= 0 {
		t.Fatalf("expected positive affinity weights, got source=%v tag=%v kw=%v", prof.Source, prof.Tag, prof.KW)
	}

	req.Action = "dismiss"
	liked, dismissed, err = recordBuzzingFeedback(email, req)
	if err != nil || liked || !dismissed {
		t.Fatalf("dismiss failed: liked=%v dismissed=%v err=%v", liked, dismissed, err)
	}
	fb = loadBuzzingFeedbackMap(email)
	if fb["item-rt-1"] != "dismiss" {
		t.Fatalf("expected persisted dismiss feedback, got %q", fb["item-rt-1"])
	}
}
