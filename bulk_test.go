package main

import (
	"net/http"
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
