package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func testApp(t *testing.T) (*App, http.Handler) {
	t.Helper()
	store, err := loadStore(filepath.Join(t.TempDir(), "nav.json"))
	if err != nil {
		t.Fatal(err)
	}
	app := &App{store: store, attempts: map[string]*loginAttempt{}}
	return app, app.routes()
}

func request(t *testing.T, handler http.Handler, method, path, body string, cookie *http.Cookie, csrf string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	if csrf != "" {
		req.Header.Set("X-CSRF-Token", csrf)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestSetupLoginAndLinkCRUD(t *testing.T) {
	_, handler := testApp(t)

	rec := request(t, handler, http.MethodGet, "/api/state", "", nil, "")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated state status = %d", rec.Code)
	}

	rec = request(t, handler, http.MethodPost, "/api/setup", `{"username":"admin","password":"correct horse battery staple"}`, nil, "")
	if rec.Code != http.StatusCreated {
		t.Fatalf("setup status = %d body=%s", rec.Code, rec.Body.String())
	}
	var setupResp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &setupResp); err != nil {
		t.Fatal(err)
	}
	csrf, _ := setupResp["csrfToken"].(string)
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 || csrf == "" {
		t.Fatalf("missing session cookie or csrf token")
	}
	cookie := cookies[0]

	rec = request(t, handler, http.MethodGet, "/api/state", "", cookie, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("empty state status = %d body=%s", rec.Code, rec.Body.String())
	}
	if !bytes.Contains(rec.Body.Bytes(), []byte(`"links":[]`)) {
		t.Fatalf("empty links must encode as [] not null: %s", rec.Body.String())
	}

	rec = request(t, handler, http.MethodPost, "/api/links", `{"name":"Example","url":"example.com","categoryId":"cat-common","tags":["demo"],"aliases":["ex"]}`, cookie, "")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("missing csrf status = %d", rec.Code)
	}

	rec = request(t, handler, http.MethodPost, "/api/links", `{"name":"Example","url":"example.com","categoryId":"cat-common","tags":["demo"],"aliases":["ex"]}`, cookie, csrf)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create link status = %d body=%s", rec.Code, rec.Body.String())
	}
	var link Link
	if err := json.Unmarshal(rec.Body.Bytes(), &link); err != nil {
		t.Fatal(err)
	}
	if link.URL != "https://example.com" {
		t.Fatalf("normalized URL = %q", link.URL)
	}

	rec = request(t, handler, http.MethodPost, "/api/links/"+link.ID+"/open", `{}`, cookie, csrf)
	if rec.Code != http.StatusOK {
		t.Fatalf("open link status = %d", rec.Code)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &link); err != nil {
		t.Fatal(err)
	}
	if link.ClickCount != 1 {
		t.Fatalf("click count = %d", link.ClickCount)
	}

	rec = request(t, handler, http.MethodGet, "/api/export", "", cookie, "")
	if rec.Code != http.StatusOK || !bytes.Contains(rec.Body.Bytes(), []byte("Example")) {
		t.Fatalf("export status/body = %d %s", rec.Code, rec.Body.String())
	}
	if bytes.Contains(rec.Body.Bytes(), []byte("passwordHash")) {
		t.Fatal("export leaked password hash")
	}

	rec = request(t, handler, http.MethodDelete, "/api/links/"+link.ID, "", cookie, csrf)
	if rec.Code != http.StatusOK {
		t.Fatalf("delete link status = %d", rec.Code)
	}
}

func TestLoginRejectsWrongPassword(t *testing.T) {
	app, handler := testApp(t)
	hash, salt, iterations := hashPassword("right-password")
	app.store.data.User = &User{Username: "admin", PasswordHash: hash, Salt: salt, Iterations: iterations}
	if err := app.store.saveLocked(); err != nil {
		t.Fatal(err)
	}
	rec := request(t, handler, http.MethodPost, "/api/login", `{"username":"admin","password":"wrong-password"}`, nil, "")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong password status = %d", rec.Code)
	}
	rec = request(t, handler, http.MethodPost, "/api/login", `{"username":"admin","password":"right-password"}`, nil, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("right password status = %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestImportBookmarks(t *testing.T) {
	app, handler := testApp(t)
	hash, salt, iterations := hashPassword("right-password")
	app.store.data.User = &User{Username: "admin", PasswordHash: hash, Salt: salt, Iterations: iterations}
	token, sess := app.createSessionLocked("admin")
	if err := app.store.saveLocked(); err != nil {
		t.Fatal(err)
	}
	cookie := &http.Cookie{Name: sessionCookie, Value: token}
	body := `<DL><DT><A HREF="https://example.org/docs">Example Docs</A></DL>`
	rec := request(t, handler, http.MethodPost, "/api/import?mode=merge", body, cookie, sess.CSRFToken)
	if rec.Code != http.StatusOK {
		t.Fatalf("import status = %d body=%s", rec.Code, rec.Body.String())
	}
	if len(app.store.data.Links) != 1 || app.store.data.Links[0].Name != "Example Docs" {
		t.Fatalf("unexpected imported links: %+v", app.store.data.Links)
	}
}

func formRequest(t *testing.T, handler http.Handler, method, path, body string, cookie *http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestMultiPageAuthAndPages(t *testing.T) {
	_, handler := testApp(t)

	// Unauthenticated page requests return the login page directly,
	// without any navigation content.
	rec := request(t, handler, http.MethodGet, "/", "", nil, "")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated home status = %d", rec.Code)
	}
	if !bytes.Contains(rec.Body.Bytes(), []byte("创建管理员账号")) || bytes.Contains(rec.Body.Bytes(), []byte("个人启动台")) {
		t.Fatalf("unauthenticated home must be login page only: %s", rec.Body.String())
	}
	rec = request(t, handler, http.MethodGet, "/settings", "", nil, "")
	if rec.Code != http.StatusUnauthorized || !bytes.Contains(rec.Body.Bytes(), []byte("创建管理员账号")) {
		t.Fatalf("unauthenticated settings must return login page, status=%d", rec.Code)
	}

	// First-run setup through the login page form.
	rec = formRequest(t, handler, http.MethodPost, "/setup", "username=admin&password=correct+horse+battery+staple", nil)
	if rec.Code != http.StatusOK || !bytes.Contains(rec.Body.Bytes(), []byte("个人启动台")) || bytes.Contains(rec.Body.Bytes(), []byte(`action="/login"`)) {
		t.Fatalf("setup must directly return nav page, status=%d body=%s", rec.Code, rec.Body.String())
	}
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("setup must set one session cookie")
	}
	cookie := cookies[0]

	// Home is its own page and must not contain the login form.
	rec = request(t, handler, http.MethodGet, "/", "", cookie, "")
	if rec.Code != http.StatusOK || !bytes.Contains(rec.Body.Bytes(), []byte("个人启动台")) {
		t.Fatalf("home status/body = %d %s", rec.Code, rec.Body.String())
	}
	if bytes.Contains(rec.Body.Bytes(), []byte("创建管理员账号")) || bytes.Contains(rec.Body.Bytes(), []byte(`action="/login"`)) {
		t.Fatalf("home must not contain login form")
	}

	// Extract CSRF token from the rendered page and create a link via form.
	body := rec.Body.String()
	const marker = `name="csrf-token" content="`
	start := strings.Index(body, marker)
	if start < 0 {
		t.Fatalf("home page missing csrf meta")
	}
	rest := body[start+len(marker):]
	csrf := rest[:strings.Index(rest, `"`)]
	form := "csrf_token=" + csrf + "&name=Example&url=example.com&categoryId=cat-common&tags=demo&aliases=ex&color=%234f46e5"
	rec = formRequest(t, handler, http.MethodPost, "/links", form, cookie)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("create link form status = %d body=%s", rec.Code, rec.Body.String())
	}

	// Login success also directly returns the nav page.
	rec = formRequest(t, handler, http.MethodPost, "/login", "username=admin&password=correct+horse+battery+staple", nil)
	if rec.Code != http.StatusOK || !bytes.Contains(rec.Body.Bytes(), []byte("个人启动台")) || bytes.Contains(rec.Body.Bytes(), []byte(`action="/login"`)) {
		t.Fatalf("login must directly return nav page, status=%d", rec.Code)
	}

	for path, want := range map[string]string{
		"/links/new":     "添加链接",
		"/categories":    "分类管理",
		"/settings":      "站点设置",
		"/import-export": "导入导出",
	} {
		rec = request(t, handler, http.MethodGet, path, "", cookie, "")
		if rec.Code != http.StatusOK || !bytes.Contains(rec.Body.Bytes(), []byte(want)) {
			t.Fatalf("page %s status/body = %d", path, rec.Code)
		}
	}
}

func TestLoginStaticAssetsArePublic(t *testing.T) {
	_, handler := testApp(t)
	for path, want := range map[string]string{
		"/assets/app.css":       ".auth-wrap",
		"/assets/app.js":        "Progressive enhancement only",
		"/icon.svg":             "<svg",
		"/manifest.webmanifest": `"start_url"`,
	} {
		rec := request(t, handler, http.MethodGet, path, "", nil, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("unauthenticated GET %s status = %d body=%s", path, rec.Code, rec.Body.String())
		}
		if !bytes.Contains(rec.Body.Bytes(), []byte(want)) {
			t.Fatalf("GET %s body missing %q", path, want)
		}
	}
}

func TestLoginPageDoesNotLeakUsernameAndLegacyAssets(t *testing.T) {
	_, handler := testApp(t)
	rec := formRequest(t, handler, http.MethodPost, "/setup", "username=secretname&password=correct-horse-battery", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("setup status = %d", rec.Code)
	}
	cookie := rec.Result().Cookies()[0]

	// Public login page must not reveal the stored username.
	rec = request(t, handler, http.MethodGet, "/login", "", nil, "")
	if rec.Code != http.StatusOK || bytes.Contains(rec.Body.Bytes(), []byte("secretname")) {
		t.Fatalf("login page leaked username, status=%d body=%s", rec.Code, rec.Body.String())
	}
	if !bytes.Contains(rec.Body.Bytes(), []byte("<title>登录</title>")) || !bytes.Contains(rec.Body.Bytes(), []byte("<h1>登录</h1>")) {
		t.Fatalf("login page title must be exactly 登录: %s", rec.Body.String())
	}

	// Legacy service worker and favicon must not return the login page.
	rec = request(t, handler, http.MethodGet, "/sw.js", "", nil, "")
	if rec.Code != http.StatusOK || !bytes.Contains(rec.Body.Bytes(), []byte("unregister")) {
		t.Fatalf("sw.js status/body = %d %s", rec.Code, rec.Body.String())
	}
	rec = request(t, handler, http.MethodGet, "/favicon.ico", "", nil, "")
	if rec.Code != http.StatusMovedPermanently {
		t.Fatalf("favicon status = %d", rec.Code)
	}

	// Home page must not rely on inline handlers the CSP would block.
	rec = request(t, handler, http.MethodGet, "/", "", cookie, "")
	if bytes.Contains(rec.Body.Bytes(), []byte("onerror=")) || bytes.Contains(rec.Body.Bytes(), []byte("onchange=")) {
		t.Fatalf("home page contains CSP-blocked inline handler")
	}
	// Unversioned static assets revalidate so a replaced binary is not
	// masked by cache, while the fingerprinted URLs pages actually
	// reference are immutable and need no revalidation round trip.
	rec = request(t, handler, http.MethodGet, "/assets/app.js", "", nil, "")
	if rec.Header().Get("Cache-Control") != "no-cache" {
		t.Fatalf("asset cache-control = %q", rec.Header().Get("Cache-Control"))
	}
	for _, path := range []string{"/assets/app.css?v=" + assetVersion, "/assets/app.js?v=" + assetVersion, "/icon.svg?v=" + assetVersion} {
		rec = request(t, handler, http.MethodGet, path, "", nil, "")
		if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "public, max-age=31536000, immutable" {
			t.Fatalf("versioned asset %s status/cache = %d %q", path, rec.Code, rec.Header().Get("Cache-Control"))
		}
	}
	rec = request(t, handler, http.MethodGet, "/assets/app.js?v=stale", "", nil, "")
	if rec.Header().Get("Cache-Control") != "no-cache" {
		t.Fatalf("stale-version asset cache-control = %q", rec.Header().Get("Cache-Control"))
	}
	// Pages must reference the fingerprinted asset URLs.
	rec = request(t, handler, http.MethodGet, "/login", "", nil, "")
	for _, want := range []string{"/assets/app.css?v=" + assetVersion, "/assets/app.js?v=" + assetVersion} {
		if !bytes.Contains(rec.Body.Bytes(), []byte(want)) {
			t.Fatalf("login page missing versioned asset %q", want)
		}
	}
}

func TestHomeRendersAllLinksForLocalCategorySwitching(t *testing.T) {
	_, handler := testApp(t)
	rec := request(t, handler, http.MethodPost, "/api/setup", `{"username":"admin","password":"correct horse battery staple"}`, nil, "")
	if rec.Code != http.StatusCreated {
		t.Fatalf("setup status = %d body=%s", rec.Code, rec.Body.String())
	}
	var setupResp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &setupResp); err != nil {
		t.Fatal(err)
	}
	csrf, _ := setupResp["csrfToken"].(string)
	cookie := rec.Result().Cookies()[0]
	for _, body := range []string{
		`{"name":"WorkLink","url":"work.example.com","categoryId":"cat-work"}`,
		`{"name":"LifeLink","url":"life.example.com","categoryId":"cat-life"}`,
	} {
		rec = request(t, handler, http.MethodPost, "/api/links", body, cookie, csrf)
		if rec.Code != http.StatusCreated {
			t.Fatalf("create link status = %d body=%s", rec.Code, rec.Body.String())
		}
	}

	// Even when one category is selected, the page carries every link so
	// the browser can switch categories without another server request.
	rec = request(t, handler, http.MethodGet, "/?tab=cat-work", "", cookie, "")
	body := rec.Body.String()
	for _, want := range []string{"WorkLink", "LifeLink", `data-tab="cat-work"`, `data-tab="cat-life"`, `data-category="cat-work"`, `data-category="cat-life"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("home page missing %q", want)
		}
	}
	if !strings.Contains(body, "LifeLink") || !strings.Contains(body, "hidden") {
		t.Fatalf("non-selected category link should be present but hidden")
	}

	rec = request(t, handler, http.MethodGet, "/assets/app.js", "", nil, "")
	if !bytes.Contains(rec.Body.Bytes(), []byte("category switching is")) || !bytes.Contains(rec.Body.Bytes(), []byte("event.preventDefault()")) {
		t.Fatalf("app.js must switch categories locally")
	}
}

func TestLegacyAddressFieldsAreIgnored(t *testing.T) {
	_, handler := testApp(t)
	rec := formRequest(t, handler, http.MethodPost, "/setup", "username=admin&password=correct+horse+battery+staple", nil)
	cookie := rec.Result().Cookies()[0]
	for _, path := range []string{"/", "/links/new", "/settings"} {
		rec = request(t, handler, http.MethodGet, path, "", cookie, "")
		for _, unwanted := range []string{"公网地址", "内网地址", "addressMode", "internalUrl"} {
			if bytes.Contains(rec.Body.Bytes(), []byte(unwanted)) {
				t.Fatalf("page %s still contains removed feature %q", path, unwanted)
			}
		}
	}
}
