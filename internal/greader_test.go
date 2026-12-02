package internal

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func setupGReaderTestEnv(t *testing.T) (*gin.Engine, string, func()) {
	t.Helper()
	gin.SetMode(gin.TestMode)

	origDB := globalDB
	origCache := globalGReaderIDs
	origGReaderPass := GReaderPassword

	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open memory sqlite: %v", err)
	}
	if err := db.AutoMigrate(&Article{}, &Feed{}, &UserPreference{}, &Category{}); err != nil {
		t.Fatalf("automigrate: %v", err)
	}

	globalDB = db
	globalGReaderIDs = &greaderUIDCache{users: make(map[string]map[int64]string)}
	GReaderPassword = ""

	email := "alice@example.com"
	now := time.Now().Unix()

	if err := db.Create(&UserPreference{
		Email:           email,
		GReaderPassword: "secret-api-password",
		CreateAt:        now,
		UpdateAt:        now,
	}).Error; err != nil {
		t.Fatalf("create pref: %v", err)
	}
	if err := db.Create(&Category{Name: "Tech", Color: "#007bff", Email: email, CreateAt: now, UpdateAt: now}).Error; err != nil {
		t.Fatalf("create category: %v", err)
	}

	feed1 := Feed{
		URL:        "https://blog.example.com/feed.xml",
		Title:      "Example Tech Blog",
		Email:      email,
		Categories: "Tech",
		CreateAt:   now - 3600,
	}
	feed2 := Feed{
		URL:      "https://news.example.org/rss",
		Title:    "Example News",
		Email:    email,
		CreateAt: now - 3600,
	}
	if err := db.Create(&feed1).Error; err != nil {
		t.Fatalf("create feed1: %v", err)
	}
	if err := db.Create(&feed2).Error; err != nil {
		t.Fatalf("create feed2: %v", err)
	}

	articles := []Article{
		{
			Uid:       "11111111-1111-4111-8111-111111111111",
			Name:      feed1.Title,
			FeedID:    feed1.ID,
			Email:     email,
			Title:     "Unread Tech Post",
			Link:      "https://blog.example.com/posts/1",
			Read:      false,
			Favorite:  false,
			CreateAt:  now - 100,
			PublishAt: now - 100,
			Content:   "<p>Hello NetNewsWire</p>",
		},
		{
			Uid:       "22222222-2222-4222-8222-222222222222",
			Name:      feed1.Title,
			FeedID:    feed1.ID,
			Email:     email,
			Title:     "Read Starred Post",
			Link:      "https://blog.example.com/posts/2",
			Read:      true,
			Favorite:  true,
			CreateAt:  now - 200,
			PublishAt: now - 200,
			Content:   "<p>Starred body</p>",
		},
		{
			Uid:       "33333333-3333-4333-8333-333333333333",
			Name:      feed2.Title,
			FeedID:    feed2.ID,
			Email:     email,
			Title:     "Unread News Post",
			Link:      "https://news.example.org/3",
			Read:      false,
			Favorite:  false,
			CreateAt:  now - 50,
			PublishAt: now - 50,
			Content:   "<p>News body</p>",
		},
		{
			Uid:       "44444444-4444-4444-8444-444444444444",
			Name:      feed2.Title,
			FeedID:    feed2.ID,
			Email:     email,
			Title:     "Deleted Post",
			Link:      "https://news.example.org/4",
			Read:      false,
			Deleted:   true,
			CreateAt:  now - 10,
			PublishAt: now - 10,
			Content:   "<p>Should not appear</p>",
		},
	}
	if err := db.Create(&articles).Error; err != nil {
		t.Fatalf("create articles: %v", err)
	}

	r := gin.New()
	registerGReaderRoutes(r)

	cleanup := func() {
		globalDB = origDB
		globalGReaderIDs = origCache
		GReaderPassword = origGReaderPass
	}
	return r, email, cleanup
}

func doGReaderReq(r *gin.Engine, method, path, authToken, formBody string) *httptest.ResponseRecorder {
	var bodyReader *strings.Reader
	if formBody != "" {
		bodyReader = strings.NewReader(formBody)
	} else {
		bodyReader = strings.NewReader("")
	}
	req := httptest.NewRequest(method, path, bodyReader)
	if method == http.MethodPost && formBody != "" {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if authToken != "" {
		req.Header.Set("Authorization", "GoogleLogin auth="+authToken)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func TestGReaderNetNewsWireLifecycle(t *testing.T) {
	r, email, cleanup := setupGReaderTestEnv(t)
	defer cleanup()

	// 1. ClientLogin fails with wrong password
	bad := doGReaderReq(r, http.MethodPost, "/api/greader.php/accounts/ClientLogin", "",
		url.Values{"Email": {email}, "Passwd": {"wrong"}}.Encode())
	if bad.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on wrong password, got %d", bad.Code)
	}

	// 2. ClientLogin succeeds and parses exactly like NetNewsWire (split on '=' expects 2 items)
	loginResp := doGReaderReq(r, http.MethodPost, "/api/greader.php/accounts/ClientLogin", "",
		url.Values{"Email": {email}, "Passwd": {"secret-api-password"}}.Encode())
	if loginResp.Code != http.StatusOK {
		t.Fatalf("expected 200 on ClientLogin, got %d: %s", loginResp.Code, loginResp.Body.String())
	}
	var authToken string
	for _, line := range strings.Split(strings.TrimSpace(loginResp.Body.String()), "\n") {
		parts := strings.Split(line, "=")
		if len(parts) != 2 {
			t.Fatalf("ClientLogin line must have exactly one '=' for NetNewsWire compatibility, got %q", line)
		}
		if parts[0] == "Auth" {
			authToken = parts[1]
		}
	}
	if authToken == "" {
		t.Fatalf("missing Auth token in ClientLogin response: %s", loginResp.Body.String())
	}

	// 3. Unauthenticated request is rejected
	unauth := doGReaderReq(r, http.MethodGet, "/api/greader.php/reader/api/0/subscription/list?output=json", "", "")
	if unauth.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without auth header, got %d", unauth.Code)
	}

	// 4. Write token
	tokResp := doGReaderReq(r, http.MethodGet, "/api/greader.php/reader/api/0/token", authToken, "")
	if tokResp.Code != http.StatusOK || strings.TrimSpace(tokResp.Body.String()) == "" {
		t.Fatalf("unexpected token response: %d %q", tokResp.Code, tokResp.Body.String())
	}
	writeToken := strings.TrimSpace(tokResp.Body.String())

	// 5. Tag list
	tagResp := doGReaderReq(r, http.MethodGet, "/api/greader.php/reader/api/0/tag/list?output=json", authToken, "")
	if tagResp.Code != http.StatusOK {
		t.Fatalf("tag/list failed: %d", tagResp.Code)
	}
	var tags greaderTagList
	if err := json.Unmarshal(tagResp.Body.Bytes(), &tags); err != nil {
		t.Fatalf("decode tag/list: %v", err)
	}
	foundTech := false
	for _, tag := range tags.Tags {
		if tag.ID == "user/-/label/Tech" {
			foundTech = true
		}
	}
	if !foundTech {
		t.Fatalf("expected user/-/label/Tech in tags, got %+v", tags.Tags)
	}

	// 6. Subscription list
	subResp := doGReaderReq(r, http.MethodGet, "/api/greader.php/reader/api/0/subscription/list?output=json", authToken, "")
	if subResp.Code != http.StatusOK {
		t.Fatalf("subscription/list failed: %d", subResp.Code)
	}
	var subs greaderSubscriptionList
	if err := json.Unmarshal(subResp.Body.Bytes(), &subs); err != nil {
		t.Fatalf("decode subscription/list: %v", err)
	}
	if len(subs.Subscriptions) != 2 {
		t.Fatalf("expected 2 subscriptions, got %d", len(subs.Subscriptions))
	}

	// 7. Unread item IDs (excluding deleted and read)
	unreadResp := doGReaderReq(r, http.MethodGet,
		"/api/greader.php/reader/api/0/stream/items/ids?n=1000&output=json&s=user/-/state/com.google/reading-list&xt=user/-/state/com.google/read",
		authToken, "")
	if unreadResp.Code != http.StatusOK {
		t.Fatalf("unread ids failed: %d", unreadResp.Code)
	}
	var unreadIDs greaderItemIDsResponse
	if err := json.Unmarshal(unreadResp.Body.Bytes(), &unreadIDs); err != nil {
		t.Fatalf("decode unread ids: %v", err)
	}
	if len(unreadIDs.ItemRefs) != 2 {
		t.Fatalf("expected 2 unread ids, got %d: %+v", len(unreadIDs.ItemRefs), unreadIDs.ItemRefs)
	}

	// Verify NetNewsWire's exact decimal -> 16-hex round-trip for stream/items/contents
	var formParts []string
	formParts = append(formParts, "T="+writeToken, "output=json")
	for _, ref := range unreadIDs.ItemRefs {
		idInt, err := strconv.ParseInt(ref.ID, 10, 64)
		if err != nil {
			t.Fatalf("NetNewsWire requires decimal int64 in itemRefs.id, got %q: %v", ref.ID, err)
		}
		formParts = append(formParts, fmt.Sprintf("i=tag:google.com,2005:reader/item/%016x", uint64(idInt)))
	}

	contentsResp := doGReaderReq(r, http.MethodPost, "/api/greader.php/reader/api/0/stream/items/contents", authToken, strings.Join(formParts, "&"))
	if contentsResp.Code != http.StatusOK {
		t.Fatalf("stream/items/contents failed: %d %s", contentsResp.Code, contentsResp.Body.String())
	}
	var contents greaderStreamContents
	if err := json.Unmarshal(contentsResp.Body.Bytes(), &contents); err != nil {
		t.Fatalf("decode contents: %v", err)
	}
	if len(contents.Items) != 2 {
		t.Fatalf("expected 2 items, got %d", len(contents.Items))
	}
	for i, item := range contents.Items {
		// Mirror NetNewsWire's ReaderAPIEntry.uniqueID(variant: .freshRSS)
		parts := strings.Split(item.ID, "/")
		hexPart := parts[len(parts)-1]
		u, err := strconv.ParseUint(hexPart, 16, 64)
		if err != nil {
			t.Fatalf("invalid hex item id %q: %v", item.ID, err)
		}
		if strconv.FormatInt(int64(u), 10) != unreadIDs.ItemRefs[i].ID {
			t.Fatalf("round-trip id mismatch: ref=%s item=%s", unreadIDs.ItemRefs[i].ID, item.ID)
		}
		if item.Summary.Content == "" || item.Origin.StreamID == "" || len(item.Alternate) == 0 {
			t.Fatalf("incomplete item payload: %+v", item)
		}
	}

	// 8. Pagination test on stream/items/ids (n=1)
	page1Resp := doGReaderReq(r, http.MethodGet,
		"/api/greader.php/reader/api/0/stream/items/ids?n=1&output=json&s=user/-/state/com.google/reading-list",
		authToken, "")
	var page1 greaderItemIDsResponse
	if err := json.Unmarshal(page1Resp.Body.Bytes(), &page1); err != nil {
		t.Fatalf("decode page1: %v", err)
	}
	if len(page1.ItemRefs) != 1 || page1.Continuation != "1" {
		t.Fatalf("expected 1 item + continuation=1, got %+v", page1)
	}

	// 9. edit-tag: mark first unread item as read AND starred
	firstIDInt, _ := strconv.ParseInt(unreadIDs.ItemRefs[0].ID, 10, 64)
	firstLongID := fmt.Sprintf("tag:google.com,2005:reader/item/%016x", uint64(firstIDInt))
	editResp := doGReaderReq(r, http.MethodPost, "/api/greader.php/reader/api/0/edit-tag", authToken,
		"T="+writeToken+"&i="+firstLongID+"&a=user/-/state/com.google/read&a=user/-/state/com.google/starred")
	if editResp.Code != http.StatusOK || editResp.Body.String() != "OK" {
		t.Fatalf("edit-tag failed: %d %q", editResp.Code, editResp.Body.String())
	}

	// Confirm unread count dropped to 1 and starred count increased to 2
	unreadAfter := doGReaderReq(r, http.MethodGet,
		"/api/greader.php/reader/api/0/stream/items/ids?n=1000&output=json&s=user/-/state/com.google/reading-list&xt=user/-/state/com.google/read",
		authToken, "")
	var unreadAfterIDs greaderItemIDsResponse
	_ = json.Unmarshal(unreadAfter.Body.Bytes(), &unreadAfterIDs)
	if len(unreadAfterIDs.ItemRefs) != 1 {
		t.Fatalf("expected 1 unread after mark read, got %d", len(unreadAfterIDs.ItemRefs))
	}

	starredAfter := doGReaderReq(r, http.MethodGet,
		"/api/greader.php/reader/api/0/stream/items/ids?n=1000&output=json&s=user/-/state/com.google/starred",
		authToken, "")
	var starredIDs greaderItemIDsResponse
	_ = json.Unmarshal(starredAfter.Body.Bytes(), &starredIDs)
	if len(starredIDs.ItemRefs) != 2 {
		t.Fatalf("expected 2 starred items, got %d", len(starredIDs.ItemRefs))
	}

	// 10. subscription/edit: rename & move folder, then rename-tag, then disable-tag
	subID := subs.Subscriptions[0].ID
	moveResp := doGReaderReq(r, http.MethodPost, "/api/greader.php/reader/api/0/subscription/edit", authToken,
		"T="+writeToken+"&s="+subID+"&ac=edit&t=Renamed+Blog&a=user/-/label/Reading")
	if moveResp.Code != http.StatusOK {
		t.Fatalf("subscription/edit failed: %d", moveResp.Code)
	}
	renameTagResp := doGReaderReq(r, http.MethodPost, "/api/greader.php/reader/api/0/rename-tag", authToken,
		"T="+writeToken+"&s=user/-/label/Reading&dest=user/-/label/LongReads")
	if renameTagResp.Code != http.StatusOK {
		t.Fatalf("rename-tag failed: %d", renameTagResp.Code)
	}
	subResp2 := doGReaderReq(r, http.MethodGet, "/api/greader.php/reader/api/0/subscription/list?output=json", authToken, "")
	var subs2 greaderSubscriptionList
	_ = json.Unmarshal(subResp2.Body.Bytes(), &subs2)
	matched := false
	for _, s := range subs2.Subscriptions {
		if s.ID == subID && s.Title == "Renamed Blog" && len(s.Categories) == 1 && s.Categories[0].Label == "LongReads" {
			matched = true
		}
	}
	if !matched {
		t.Fatalf("expected renamed title & LongReads folder, got %+v", subs2.Subscriptions)
	}

	// 11. Changing API password immediately revokes existing token
	globalDB.Model(&UserPreference{}).Where("email = ?", email).Update("greader_password", "rotated-password")
	revoked := doGReaderReq(r, http.MethodGet, "/api/greader.php/reader/api/0/tag/list?output=json", authToken, "")
	if revoked.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 after password rotation, got %d", revoked.Code)
	}
}

func TestGReaderStreamContentsAndMarkAllRead(t *testing.T) {
	r, email, cleanup := setupGReaderTestEnv(t)
	defer cleanup()

	loginResp := doGReaderReq(r, http.MethodPost, "/api/greader.php/accounts/ClientLogin", "",
		url.Values{"Email": {email}, "Passwd": {"secret-api-password"}}.Encode())
	var authToken string
	for _, line := range strings.Split(strings.TrimSpace(loginResp.Body.String()), "\n") {
		if strings.HasPrefix(line, "Auth=") {
			authToken = strings.TrimPrefix(line, "Auth=")
		}
	}

	scResp := doGReaderReq(r, http.MethodGet,
		"/api/greader.php/reader/api/0/stream/contents/user/-/state/com.google/reading-list?xt=user/-/state/com.google/read",
		authToken, "")
	if scResp.Code != http.StatusOK {
		t.Fatalf("stream/contents failed: %d %s", scResp.Code, scResp.Body.String())
	}
	var sc greaderStreamContents
	if err := json.Unmarshal(scResp.Body.Bytes(), &sc); err != nil {
		t.Fatalf("decode stream/contents: %v", err)
	}
	if len(sc.Items) != 2 {
		t.Fatalf("expected 2 unread items in stream/contents, got %d", len(sc.Items))
	}

	markResp := doGReaderReq(r, http.MethodPost, "/api/greader.php/reader/api/0/mark-all-as-read", authToken,
		"s=user/-/state/com.google/reading-list")
	if markResp.Code != http.StatusOK {
		t.Fatalf("mark-all-as-read failed: %d", markResp.Code)
	}

	ucResp := doGReaderReq(r, http.MethodGet, "/api/greader.php/reader/api/0/unread-count", authToken, "")
	var uc greaderUnreadCountResponse
	_ = json.Unmarshal(ucResp.Body.Bytes(), &uc)
	if uc.Max != 0 {
		t.Fatalf("expected 0 unread after mark-all-as-read, got %d", uc.Max)
	}
}
