package main

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPinyinSearchText(t *testing.T) {
	got := pinyinSearchText("网盘 GitHub 运维")
	for _, want := range []string{"wangpan", "wp", "yunwei", "yw"} {
		if !strings.Contains(got, want) {
			t.Fatalf("pinyin %q missing %q", got, want)
		}
	}
}

func TestHomePinyinKeyboardAndLocalIcon(t *testing.T) {
	app, handler := testApp(t)
	rec := formRequest(t, handler, http.MethodPost, "/setup", "username=admin&password=correct+horse+battery+staple", nil)
	cookie := rec.Result().Cookies()[0]
	app.store.mu.Lock()
	app.store.data.Links = []Link{{ID: "wp", Name: "网盘", URL: "https://example.com", CategoryID: "cat-common", IconURL: "https://example.com/favicon.ico"}}
	_ = app.store.saveLocked()
	// Pre-seed the local icon cache; serving must not need the origin.
	dir := app.store.iconCacheDir()
	_ = os.MkdirAll(dir, 0o700)
	key := iconCacheKey("https://example.com/favicon.ico")
	_ = os.WriteFile(filepath.Join(dir, key), []byte("fake-png"), 0o600)
	_ = os.WriteFile(filepath.Join(dir, key+".type"), []byte("image/png"), 0o600)
	app.store.mu.Unlock()

	for _, query := range []string{"wangpan", "wp"} {
		rec = request(t, handler, http.MethodGet, "/?q="+query, "", cookie, "")
		if !strings.Contains(rec.Body.String(), "网盘") || strings.Contains(rec.Body.String(), `data-pinned="0" hidden`) {
			t.Fatalf("pinyin query %s did not match: %s", query, rec.Body.String())
		}
	}
	rec = request(t, handler, http.MethodGet, "/", "", cookie, "")
	body := rec.Body.String()
	if !strings.Contains(body, `src="/icons/wp?v=`) || strings.Contains(body, `src="https://example.com/favicon.ico"`) {
		t.Fatalf("home must use local icon cache: %s", body)
	}
	if !strings.Contains(body, "键盘快捷键") || !strings.Contains(body, "Alt+1") {
		t.Fatalf("home missing keyboard help")
	}
	rec = request(t, handler, http.MethodGet, "/icons/wp", "", cookie, "")
	if rec.Code != http.StatusOK || rec.Body.String() != "fake-png" || rec.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("cached icon status=%d type=%s body=%s", rec.Code, rec.Header().Get("Content-Type"), rec.Body.String())
	}
	if !strings.Contains(rec.Header().Get("Cache-Control"), "immutable") {
		t.Fatalf("cached icon missing long cache header")
	}
	// Unauthenticated icon requests return the login page, not the icon.
	rec = request(t, handler, http.MethodGet, "/icons/wp", "", nil, "")
	if rec.Code != http.StatusUnauthorized || rec.Body.String() == "fake-png" {
		t.Fatalf("unauthenticated icon status=%d", rec.Code)
	}
}
