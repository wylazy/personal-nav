package main

import (
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBulkOrganizeLinks(t *testing.T) {
	app, handler := testApp(t)
	rec := formRequest(t, handler, http.MethodPost, "/setup", "username=admin&password=correct+horse+battery+staple", nil)
	cookie := rec.Result().Cookies()[0]
	var csrf string
	for _, sess := range app.store.data.Sessions {
		csrf = sess.CSRFToken
	}
	app.store.mu.Lock()
	app.store.data.Links = []Link{
		{ID: "a", Name: "A", URL: "http://127.0.0.1:1/", CategoryID: "cat-common", Tags: []string{"old", "keep"}},
		{ID: "b", Name: "B", URL: "http://127.0.0.1:1", CategoryID: "cat-common", Tags: []string{"old"}},
		{ID: "c", Name: "C", URL: "https://other.example", CategoryID: "cat-life"},
	}
	_ = app.store.saveLocked()
	app.store.mu.Unlock()

	rec = request(t, handler, http.MethodGet, "/bulk", "", cookie, "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "批量整理") || !strings.Contains(rec.Body.String(), "重复网址") {
		t.Fatalf("bulk page status/body=%d %s", rec.Code, rec.Body.String())
	}

	post := func(body string) {
		t.Helper()
		rec = formRequest(t, handler, http.MethodPost, "/bulk", "csrf_token="+csrf+"&ids=a&ids=b&"+body, cookie)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("bulk %s status=%d body=%s", body, rec.Code, rec.Body.String())
		}
	}
	post("action=move&categoryId=cat-work")
	post("action=add-tags&tags=new,keep")
	post("action=remove-tags&tags=old")
	post("action=pin")
	post("action=health-on")

	app.store.mu.Lock()
	for _, link := range app.store.data.Links[:2] {
		if link.CategoryID != "cat-work" || !link.Pinned || !link.MonitorEnabled {
			t.Fatalf("bulk update missed link: %+v", link)
		}
		joined := strings.Join(link.Tags, ",")
		if strings.Contains(joined, "old") || !strings.Contains(joined, "new") || !strings.Contains(joined, "keep") {
			t.Fatalf("bulk tags wrong: %v", link.Tags)
		}
	}
	app.store.mu.Unlock()

	post("action=delete")
	app.store.mu.Lock()
	defer app.store.mu.Unlock()
	if len(app.store.data.Links) != 1 || app.store.data.Links[0].ID != "c" {
		t.Fatalf("bulk delete wrong: %+v", app.store.data.Links)
	}
	if len(app.store.listBackupFilesLocked()) == 0 {
		t.Fatal("bulk changes did not create automatic backups")
	}
}

func TestBulkFilterRendersAllLinksHiddenAndUncategorized(t *testing.T) {
	app, handler := testApp(t)
	rec := formRequest(t, handler, http.MethodPost, "/setup", "username=admin&password=correct+horse+battery+staple", nil)
	cookie := rec.Result().Cookies()[0]
	var csrf string
	for _, sess := range app.store.data.Sessions {
		csrf = sess.CSRFToken
	}
	app.store.mu.Lock()
	app.store.data.Links = []Link{
		{ID: "a", Name: "Alpha", URL: "https://alpha.example", CategoryID: "cat-common"},
		{ID: "b", Name: "Beta", URL: "https://beta.example", CategoryID: ""},
	}
	_ = app.store.saveLocked()
	app.store.mu.Unlock()

	// Filtering must not drop rows from the page: clearing the filter in
	// the browser has to bring them back without a server round trip.
	rec = request(t, handler, http.MethodGet, "/bulk?q=alpha", "", cookie, "")
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, "Alpha") || !strings.Contains(body, "Beta") {
		t.Fatalf("filtered bulk page dropped rows: %d %s", rec.Code, body)
	}
	if !strings.Contains(body, `data-category="" hidden`) {
		t.Fatalf("non-matching row not marked hidden: %s", body)
	}
	rec = request(t, handler, http.MethodGet, "/bulk?category="+uncategorizedFilter, "", cookie, "")
	if !strings.Contains(rec.Body.String(), `data-category="cat-common" hidden`) {
		t.Fatalf("uncategorized filter wrong: %s", rec.Body.String())
	}

	// The script must uncheck rows the filter hides, or a bulk delete
	// would submit links the user can no longer see.
	js, err := os.ReadFile(filepath.Join("web", "assets", "app.js"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(js), "if (row.hidden) row.querySelector('.bulk-check').checked = false;") {
		t.Fatal("bulk filter does not uncheck hidden rows")
	}

	// Moving to "未分类" is a real target, distinct from not choosing.
	rec = formRequest(t, handler, http.MethodPost, "/bulk",
		"csrf_token="+csrf+"&ids=a&action=move&categoryId="+uncategorizedFilter, cookie)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("move to uncategorized status=%d body=%s", rec.Code, rec.Body.String())
	}
	app.store.mu.Lock()
	defer app.store.mu.Unlock()
	if app.store.data.Links[0].CategoryID != "" {
		t.Fatalf("link not moved to uncategorized: %+v", app.store.data.Links[0])
	}
}

func TestBulkNoOpCreatesNoBackupAndBackupFailureAborts(t *testing.T) {
	app, handler := testApp(t)
	rec := formRequest(t, handler, http.MethodPost, "/setup", "username=admin&password=correct+horse+battery+staple", nil)
	cookie := rec.Result().Cookies()[0]
	var csrf string
	for _, sess := range app.store.data.Sessions {
		csrf = sess.CSRFToken
	}
	app.store.mu.Lock()
	app.store.data.Links = []Link{
		{ID: "a", Name: "Alpha", URL: "https://alpha.example", CategoryID: "cat-common", Pinned: true},
	}
	_ = app.store.saveLocked()
	backupsBefore := len(app.store.listBackupFilesLocked())
	app.store.mu.Unlock()

	rec = formRequest(t, handler, http.MethodPost, "/bulk",
		"csrf_token="+csrf+"&ids=a&action=pin", cookie)
	location, _ := url.QueryUnescape(rec.Header().Get("Location"))
	if !strings.Contains(location, "无需修改") {
		t.Fatalf("no-op bulk pin location=%s", location)
	}
	app.store.mu.Lock()
	if got := len(app.store.listBackupFilesLocked()); got != backupsBefore {
		t.Fatalf("no-op created backup: before=%d after=%d", backupsBefore, got)
	}
	app.store.mu.Unlock()

	// If the pre-change snapshot cannot be written, the action must not
	// run at all instead of deleting first and only logging the failure.
	if err := os.RemoveAll(app.store.backupDir()); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(app.store.backupDir(), []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	rec = formRequest(t, handler, http.MethodPost, "/bulk",
		"csrf_token="+csrf+"&ids=a&action=delete", cookie)
	location, _ = url.QueryUnescape(rec.Header().Get("Location"))
	if !strings.Contains(location, "自动备份失败") {
		t.Fatalf("backup-failure delete location=%s", location)
	}
	app.store.mu.Lock()
	defer app.store.mu.Unlock()
	if len(app.store.data.Links) != 1 {
		t.Fatalf("delete ran despite backup failure: %+v", app.store.data.Links)
	}
}

func TestNormalizedURLForDuplicates(t *testing.T) {
	same := [][2]string{
		{"https://Example.com:443/path/", "https://example.com/path"},
		{"http://example.com:80/", "http://example.com"},
		{"https://example.com/a#section", "https://example.com/a"},
	}
	for _, pair := range same {
		if normalizedURL(pair[0]) != normalizedURL(pair[1]) {
			t.Fatalf("%q and %q should match: %q vs %q", pair[0], pair[1], normalizedURL(pair[0]), normalizedURL(pair[1]))
		}
	}
	if normalizedURL("https://example.com/Case") == normalizedURL("https://example.com/case") {
		t.Fatal("path case must stay significant")
	}
}

func TestBulkRowLayoutOverridesFullWidthCheckbox(t *testing.T) {
	css, err := webFS.ReadFile("web/assets/app.css")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		".bulk-row{display:grid;grid-template-columns:24px minmax(0,1fr) minmax(140px,280px)",
		".bulk-row .bulk-check{width:18px;height:18px;margin:0;flex:none}",
		`label input[type="checkbox"]{width:18px;height:18px;margin:0;padding:0;border:0;flex:none}`,
	} {
		if !strings.Contains(string(css), want) {
			t.Fatalf("bulk layout CSS missing %q", want)
		}
	}
}
