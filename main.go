package main

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"html"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed web
var webFS embed.FS

// assetVersion fingerprints the embedded CSS/JS/icon so pages can
// reference them as /assets/app.css?v=<hash> and browsers may cache
// those URLs immutably. Replacing the binary changes the hash whenever
// an asset changes, so a new build is never masked by a stale cache,
// while ordinary page navigation skips revalidating CSS/JS entirely.
var assetVersion = func() string {
	h := sha256.New()
	for _, name := range []string{"web/assets/app.css", "web/assets/app.js", "web/icon.svg"} {
		data, err := webFS.ReadFile(name)
		if err != nil {
			panic(err)
		}
		h.Write(data)
	}
	return hex.EncodeToString(h.Sum(nil))[:12]
}()

const (
	sessionCookie = "private_nav_session"
	sessionTTL    = 30 * 24 * time.Hour
	pbkdf2Rounds  = 210000
)

type User struct {
	Username     string `json:"username"`
	PasswordHash string `json:"passwordHash"`
	Salt         string `json:"salt"`
	Iterations   int    `json:"iterations"`
}

type Category struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Icon      string `json:"icon,omitempty"`
	SortOrder int    `json:"sortOrder"`
}

type Link struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	URL         string   `json:"url"`
	Description string   `json:"description,omitempty"`
	CategoryID  string   `json:"categoryId,omitempty"`
	Tags        []string `json:"tags,omitempty"`
	Aliases     []string `json:"aliases,omitempty"`
	Color       string   `json:"color,omitempty"`
	IconURL     string   `json:"iconUrl,omitempty"`
	Pinned      bool     `json:"pinned"`
	// Per-link health monitoring. Disabled by default; only enabled
	// links are requested by the background checker.
	MonitorEnabled         bool      `json:"monitorEnabled,omitempty"`
	MonitorIntervalMinutes int       `json:"monitorIntervalMinutes,omitempty"`
	MonitorTimeoutSeconds  int       `json:"monitorTimeoutSeconds,omitempty"`
	MonitorAllowAuth       bool      `json:"monitorAllowAuth,omitempty"`
	HealthStatus           string    `json:"healthStatus,omitempty"`
	HealthLatencyMS        int64     `json:"healthLatencyMs,omitempty"`
	HealthStatusCode       int       `json:"healthStatusCode,omitempty"`
	HealthCheckedAt        time.Time `json:"healthCheckedAt,omitempty"`
	HealthError            string    `json:"healthError,omitempty"`
	SortOrder              int       `json:"sortOrder"`
	ClickCount             int       `json:"clickCount"`
	LastOpenedAt           time.Time `json:"lastOpenedAt,omitempty"`
	CreatedAt              time.Time `json:"createdAt"`
	UpdatedAt              time.Time `json:"updatedAt"`
}

type SearchEngine struct {
	Prefix   string `json:"prefix"`
	Name     string `json:"name"`
	Template string `json:"template"`
}

type Settings struct {
	Theme   string `json:"theme"`
	Density string `json:"density"`
	Title   string `json:"title"`
}

type Session struct {
	Username  string    `json:"username"`
	CSRFToken string    `json:"csrfToken"`
	ExpiresAt time.Time `json:"expiresAt"`
}

type Data struct {
	Version       int                `json:"version"`
	User          *User              `json:"user,omitempty"`
	Categories    []Category         `json:"categories"`
	Links         []Link             `json:"links"`
	SearchEngines []SearchEngine     `json:"searchEngines"`
	Settings      Settings           `json:"settings"`
	Sessions      map[string]Session `json:"sessions,omitempty"`
}

type Store struct {
	mu             sync.Mutex
	path           string
	data           Data
	suppressBackup bool
}

type loginAttempt struct {
	count       int
	windowStart time.Time
	lockedUntil time.Time
}

type App struct {
	store          *Store
	cookieSecure   bool
	attemptsMu     sync.Mutex
	attempts       map[string]*loginAttempt
	healthMu       sync.Mutex
	healthChecking map[string]bool
}

func defaultData() Data {
	now := time.Now()
	_ = now
	return Data{
		Version: 1,
		Categories: []Category{
			{ID: "cat-common", Name: "常用", Icon: "★", SortOrder: 10},
			{ID: "cat-work", Name: "工作", Icon: "▣", SortOrder: 20},
			{ID: "cat-life", Name: "生活", Icon: "●", SortOrder: 30},
			{ID: "cat-ops", Name: "运维", Icon: "◆", SortOrder: 40},
		},
		Links: []Link{},
		SearchEngines: []SearchEngine{
			{Prefix: "g", Name: "Google", Template: "https://www.google.com/search?q={q}"},
			{Prefix: "b", Name: "Bing", Template: "https://www.bing.com/search?q={q}"},
			{Prefix: "yt", Name: "YouTube", Template: "https://www.youtube.com/results?search_query={q}"},
			{Prefix: "d", Name: "DuckDuckGo", Template: "https://duckduckgo.com/?q={q}"},
		},
		Settings: Settings{Theme: "system", Density: "comfortable", Title: "私人导航站"},
		Sessions: map[string]Session{},
	}
}

func loadStore(path string) (*Store, error) {
	s := &Store{path: path, data: defaultData()}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		if err := s.saveLocked(); err != nil {
			return nil, err
		}
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if len(strings.TrimSpace(string(b))) == 0 {
		return s, s.saveLocked()
	}
	var d Data
	if err := json.Unmarshal(b, &d); err != nil {
		return nil, fmt.Errorf("parse data file: %w", err)
	}
	if d.Categories == nil {
		d.Categories = []Category{}
	}
	if d.Links == nil {
		d.Links = []Link{}
	}
	if d.SearchEngines == nil {
		d.SearchEngines = defaultData().SearchEngines
	}
	if d.Sessions == nil {
		d.Sessions = map[string]Session{}
	}
	if d.Settings.Title == "" {
		d.Settings.Title = "私人导航站"
	}
	if d.Settings.Theme == "" {
		d.Settings.Theme = "system"
	}
	if d.Settings.Density == "" {
		d.Settings.Density = "comfortable"
	}
	d.Version = 1
	s.data = d
	return s, nil
}

func (s *Store) saveLocked() error {
	s.backupBeforeImportantChangeLocked()
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(s.data, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

func randomToken(bytes int) string {
	b := make([]byte, bytes)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

func newID(prefix string) string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return prefix + hex.EncodeToString(b)
}

func pbkdf2SHA256(password, salt []byte, iterations, keyLen int) []byte {
	hLen := sha256.Size
	numBlocks := (keyLen + hLen - 1) / hLen
	var dk []byte
	for block := 1; block <= numBlocks; block++ {
		mac := hmac.New(sha256.New, password)
		mac.Write(salt)
		mac.Write([]byte{byte(block >> 24), byte(block >> 16), byte(block >> 8), byte(block)})
		u := mac.Sum(nil)
		t := append([]byte(nil), u...)
		for i := 1; i < iterations; i++ {
			mac = hmac.New(sha256.New, password)
			mac.Write(u)
			u = mac.Sum(nil)
			for j := range t {
				t[j] ^= u[j]
			}
		}
		dk = append(dk, t...)
	}
	return dk[:keyLen]
}

func hashPassword(password string) (hash, salt string, iterations int) {
	saltBytes := make([]byte, 16)
	_, _ = rand.Read(saltBytes)
	derived := pbkdf2SHA256([]byte(password), saltBytes, pbkdf2Rounds, 32)
	return base64.RawStdEncoding.EncodeToString(derived), base64.RawStdEncoding.EncodeToString(saltBytes), pbkdf2Rounds
}

func verifyPassword(user *User, password string) bool {
	if user == nil {
		return false
	}
	salt, err1 := base64.RawStdEncoding.DecodeString(user.Salt)
	expected, err2 := base64.RawStdEncoding.DecodeString(user.PasswordHash)
	if err1 != nil || err2 != nil || user.Iterations <= 0 {
		return false
	}
	derived := pbkdf2SHA256([]byte(password), salt, user.Iterations, len(expected))
	return subtle.ConstantTimeCompare(derived, expected) == 1
}

func tokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}

func decodeJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 2<<20)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		writeError(w, http.StatusBadRequest, "请求数据格式不正确")
		return false
	}
	return true
}

func normalizeURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("网址不能为空")
	}
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", errors.New("只支持 http 或 https 网址")
	}
	return u.String(), nil
}

func cleanList(values []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, v := range values {
		v = strings.TrimSpace(v)
		if v == "" || seen[strings.ToLower(v)] {
			continue
		}
		seen[strings.ToLower(v)] = true
		out = append(out, v)
	}
	return out
}

func (a *App) currentSession(r *http.Request) (Session, string, bool) {
	cookie, err := r.Cookie(sessionCookie)
	if err != nil || cookie.Value == "" {
		return Session{}, "", false
	}
	hash := tokenHash(cookie.Value)
	a.store.mu.Lock()
	defer a.store.mu.Unlock()
	sess, ok := a.store.data.Sessions[hash]
	if !ok || time.Now().After(sess.ExpiresAt) {
		if ok {
			delete(a.store.data.Sessions, hash)
			_ = a.store.saveLocked()
		}
		return Session{}, "", false
	}
	return sess, hash, true
}

func (a *App) requireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess, _, ok := a.currentSession(r)
		if !ok {
			writeError(w, http.StatusUnauthorized, "请先登录")
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			if subtle.ConstantTimeCompare([]byte(r.Header.Get("X-CSRF-Token")), []byte(sess.CSRFToken)) != 1 {
				writeError(w, http.StatusForbidden, "CSRF 校验失败，请刷新页面后重试")
				return
			}
		}
		next(w, r)
	}
}

func (a *App) setSessionCookie(w http.ResponseWriter, r *http.Request, token string) {
	secure := a.cookieSecure || r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: token, Path: "/", MaxAge: int(sessionTTL.Seconds()),
		HttpOnly: true, Secure: secure, SameSite: http.SameSiteLaxMode,
	})
}

func (a *App) createSessionLocked(username string) (token string, sess Session) {
	token = randomToken(32)
	sess = Session{Username: username, CSRFToken: randomToken(24), ExpiresAt: time.Now().Add(sessionTTL)}
	if a.store.data.Sessions == nil {
		a.store.data.Sessions = map[string]Session{}
	}
	a.store.data.Sessions[tokenHash(token)] = sess
	return token, sess
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err == nil {
		return host
	}
	return r.RemoteAddr
}

func (a *App) loginAllowed(key string) bool {
	a.attemptsMu.Lock()
	defer a.attemptsMu.Unlock()
	attempt := a.attempts[key]
	return attempt == nil || time.Now().After(attempt.lockedUntil)
}

func (a *App) recordLoginFailure(key string) {
	a.attemptsMu.Lock()
	defer a.attemptsMu.Unlock()
	now := time.Now()
	attempt := a.attempts[key]
	if attempt == nil || now.Sub(attempt.windowStart) > 15*time.Minute {
		attempt = &loginAttempt{windowStart: now}
		a.attempts[key] = attempt
	}
	attempt.count++
	if attempt.count >= 8 {
		attempt.lockedUntil = now.Add(15 * time.Minute)
	}
}

func (a *App) clearLoginFailures(key string) {
	a.attemptsMu.Lock()
	defer a.attemptsMu.Unlock()
	delete(a.attempts, key)
}

type credentialsRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

func validateCredentials(username, password string) error {
	username = strings.TrimSpace(username)
	if len(username) < 1 || len(username) > 64 {
		return errors.New("用户名长度应为 1–64 个字符")
	}
	if len(password) < 8 || len(password) > 256 {
		return errors.New("密码长度至少为 8 个字符")
	}
	return nil
}

func (a *App) handleMe(w http.ResponseWriter, r *http.Request) {
	sess, _, ok := a.currentSession(r)
	a.store.mu.Lock()
	setupRequired := a.store.data.User == nil
	username := ""
	if a.store.data.User != nil {
		username = a.store.data.User.Username
	}
	a.store.mu.Unlock()
	resp := map[string]any{"authenticated": ok, "setupRequired": setupRequired}
	if ok {
		resp["username"] = sess.Username
		resp["csrfToken"] = sess.CSRFToken
	} else if !setupRequired {
		resp["username"] = username
	}
	writeJSON(w, http.StatusOK, resp)
}

func (a *App) handleSetup(w http.ResponseWriter, r *http.Request) {
	var req credentialsRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	req.Username = strings.TrimSpace(req.Username)
	if err := validateCredentials(req.Username, req.Password); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	a.store.mu.Lock()
	defer a.store.mu.Unlock()
	if a.store.data.User != nil {
		writeError(w, http.StatusConflict, "管理员账号已经创建")
		return
	}
	hash, salt, iterations := hashPassword(req.Password)
	a.store.data.User = &User{Username: req.Username, PasswordHash: hash, Salt: salt, Iterations: iterations}
	token, sess := a.createSessionLocked(req.Username)
	if err := a.store.saveLocked(); err != nil {
		writeError(w, http.StatusInternalServerError, "保存账号失败")
		return
	}
	a.setSessionCookie(w, r, token)
	writeJSON(w, http.StatusCreated, map[string]any{"authenticated": true, "username": req.Username, "csrfToken": sess.CSRFToken})
}

func (a *App) handleLogin(w http.ResponseWriter, r *http.Request) {
	var req credentialsRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	req.Username = strings.TrimSpace(req.Username)
	key := clientIP(r) + "|" + strings.ToLower(req.Username)
	if !a.loginAllowed(key) {
		writeError(w, http.StatusTooManyRequests, "登录失败次数过多，请 15 分钟后再试")
		return
	}
	a.store.mu.Lock()
	defer a.store.mu.Unlock()
	user := a.store.data.User
	if user == nil || user.Username != req.Username || !verifyPassword(user, req.Password) {
		a.recordLoginFailure(key)
		writeError(w, http.StatusUnauthorized, "用户名或密码不正确")
		return
	}
	a.clearLoginFailures(key)
	token, sess := a.createSessionLocked(user.Username)
	if err := a.store.saveLocked(); err != nil {
		writeError(w, http.StatusInternalServerError, "创建登录会话失败")
		return
	}
	a.setSessionCookie(w, r, token)
	writeJSON(w, http.StatusOK, map[string]any{"authenticated": true, "username": user.Username, "csrfToken": sess.CSRFToken})
}

func (a *App) handleLogout(w http.ResponseWriter, r *http.Request) {
	_, hash, _ := a.currentSession(r)
	a.store.mu.Lock()
	if hash != "" {
		delete(a.store.data.Sessions, hash)
		_ = a.store.saveLocked()
	}
	a.store.mu.Unlock()
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteLaxMode})
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (a *App) handleChangePassword(w http.ResponseWriter, r *http.Request) {
	var req struct {
		CurrentPassword string `json:"currentPassword"`
		NewPassword     string `json:"newPassword"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if len(req.NewPassword) < 8 || len(req.NewPassword) > 256 {
		writeError(w, http.StatusBadRequest, "新密码长度至少为 8 个字符")
		return
	}
	_, currentHash, _ := a.currentSession(r)
	a.store.mu.Lock()
	defer a.store.mu.Unlock()
	if !verifyPassword(a.store.data.User, req.CurrentPassword) {
		writeError(w, http.StatusUnauthorized, "当前密码不正确")
		return
	}
	hash, salt, iterations := hashPassword(req.NewPassword)
	a.store.data.User.PasswordHash = hash
	a.store.data.User.Salt = salt
	a.store.data.User.Iterations = iterations
	for hashKey := range a.store.data.Sessions {
		if hashKey != currentHash {
			delete(a.store.data.Sessions, hashKey)
		}
	}
	if err := a.store.saveLocked(); err != nil {
		writeError(w, http.StatusInternalServerError, "保存新密码失败")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func sortedCategories(categories []Category) []Category {
	out := append(make([]Category, 0, len(categories)), categories...)
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].SortOrder == out[j].SortOrder {
			return out[i].Name < out[j].Name
		}
		return out[i].SortOrder < out[j].SortOrder
	})
	return out
}

func sortedLinks(links []Link) []Link {
	out := append(make([]Link, 0, len(links)), links...)
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Pinned != out[j].Pinned {
			return out[i].Pinned
		}
		if out[i].SortOrder == out[j].SortOrder {
			return out[i].Name < out[j].Name
		}
		return out[i].SortOrder < out[j].SortOrder
	})
	return out
}

func (a *App) handleState(w http.ResponseWriter, r *http.Request) {
	a.store.mu.Lock()
	defer a.store.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{
		"categories":    sortedCategories(a.store.data.Categories),
		"links":         sortedLinks(a.store.data.Links),
		"searchEngines": a.store.data.SearchEngines,
		"settings":      a.store.data.Settings,
	})
}

type linkRequest struct {
	Name                   string   `json:"name"`
	URL                    string   `json:"url"`
	Description            string   `json:"description"`
	CategoryID             string   `json:"categoryId"`
	Tags                   []string `json:"tags"`
	Aliases                []string `json:"aliases"`
	Color                  string   `json:"color"`
	IconURL                string   `json:"iconUrl"`
	Pinned                 bool     `json:"pinned"`
	MonitorEnabled         bool     `json:"monitorEnabled"`
	MonitorIntervalMinutes int      `json:"monitorIntervalMinutes"`
	MonitorTimeoutSeconds  int      `json:"monitorTimeoutSeconds"`
	MonitorAllowAuth       bool     `json:"monitorAllowAuth"`
}

func (a *App) validateLinkRequest(req *linkRequest) error {
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" || len([]rune(req.Name)) > 100 {
		return errors.New("名称不能为空且不能超过 100 个字符")
	}
	var err error
	req.URL, err = normalizeURL(req.URL)
	if err != nil {
		return err
	}
	if strings.TrimSpace(req.IconURL) != "" {
		req.IconURL, err = normalizeURL(req.IconURL)
		if err != nil {
			return fmt.Errorf("图标地址：%w", err)
		}
	}
	req.Description = strings.TrimSpace(req.Description)
	req.Tags = cleanList(req.Tags)
	req.Aliases = cleanList(req.Aliases)
	if req.Color == "" {
		req.Color = "#4f46e5"
	}
	if !regexp.MustCompile(`^#[0-9a-fA-F]{6}$`).MatchString(req.Color) {
		return errors.New("颜色格式应为 #RRGGBB")
	}
	if !validMonitorSettings(*req) {
		return errors.New("状态检测间隔或超时设置不正确")
	}
	if req.CategoryID != "" {
		found := false
		for _, c := range a.store.data.Categories {
			if c.ID == req.CategoryID {
				found = true
				break
			}
		}
		if !found {
			return errors.New("分类不存在")
		}
	}
	return nil
}

func (a *App) handleCreateLink(w http.ResponseWriter, r *http.Request) {
	var req linkRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	a.store.mu.Lock()
	defer a.store.mu.Unlock()
	if err := a.validateLinkRequest(&req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	maxOrder := 0
	for _, l := range a.store.data.Links {
		if l.SortOrder > maxOrder {
			maxOrder = l.SortOrder
		}
	}
	now := time.Now()
	link := Link{
		ID: newID("link-"), Name: req.Name, URL: req.URL,
		Description: req.Description, CategoryID: req.CategoryID, Tags: req.Tags, Aliases: req.Aliases,
		Color: req.Color, IconURL: req.IconURL, Pinned: req.Pinned, SortOrder: maxOrder + 10,
		CreatedAt: now, UpdatedAt: now,
	}
	applyMonitorRequest(&link, req)
	a.store.data.Links = append(a.store.data.Links, link)
	if err := a.store.saveLocked(); err != nil {
		writeError(w, http.StatusInternalServerError, "保存链接失败")
		return
	}
	if link.MonitorEnabled {
		a.queueHealthCheck(link.ID)
	}
	writeJSON(w, http.StatusCreated, link)
}

func (a *App) handleUpdateLink(w http.ResponseWriter, r *http.Request) {
	var req linkRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	id := r.PathValue("id")
	a.store.mu.Lock()
	defer a.store.mu.Unlock()
	if err := a.validateLinkRequest(&req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	for i := range a.store.data.Links {
		if a.store.data.Links[i].ID != id {
			continue
		}
		l := &a.store.data.Links[i]
		l.Name, l.URL = req.Name, req.URL
		l.Description, l.CategoryID = req.Description, req.CategoryID
		l.Tags, l.Aliases, l.Color, l.IconURL, l.Pinned = req.Tags, req.Aliases, req.Color, req.IconURL, req.Pinned
		applyMonitorRequest(l, req)
		l.UpdatedAt = time.Now()
		if err := a.store.saveLocked(); err != nil {
			writeError(w, http.StatusInternalServerError, "保存链接失败")
			return
		}
		if l.MonitorEnabled {
			a.queueHealthCheck(l.ID)
		}
		writeJSON(w, http.StatusOK, *l)
		return
	}
	writeError(w, http.StatusNotFound, "链接不存在")
}

func (a *App) handleDeleteLink(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	a.store.mu.Lock()
	defer a.store.mu.Unlock()
	for i, l := range a.store.data.Links {
		if l.ID == id {
			a.store.data.Links = append(a.store.data.Links[:i], a.store.data.Links[i+1:]...)
			if err := a.store.saveLocked(); err != nil {
				writeError(w, http.StatusInternalServerError, "删除链接失败")
				return
			}
			writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
			return
		}
	}
	writeError(w, http.StatusNotFound, "链接不存在")
}

func (a *App) handleOpenLink(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	a.store.mu.Lock()
	defer a.store.mu.Unlock()
	for i := range a.store.data.Links {
		if a.store.data.Links[i].ID == id {
			a.store.data.Links[i].ClickCount++
			a.store.data.Links[i].LastOpenedAt = time.Now()
			_ = a.store.saveLocked()
			writeJSON(w, http.StatusOK, a.store.data.Links[i])
			return
		}
	}
	writeError(w, http.StatusNotFound, "链接不存在")
}

func (a *App) handleReorderLinks(w http.ResponseWriter, r *http.Request) {
	var req struct {
		IDs []string `json:"ids"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	a.store.mu.Lock()
	defer a.store.mu.Unlock()
	orders := map[string]int{}
	for i, id := range req.IDs {
		orders[id] = (i + 1) * 10
	}
	for i := range a.store.data.Links {
		if order, ok := orders[a.store.data.Links[i].ID]; ok {
			a.store.data.Links[i].SortOrder = order
		}
	}
	if err := a.store.saveLocked(); err != nil {
		writeError(w, http.StatusInternalServerError, "保存排序失败")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

type categoryRequest struct {
	Name string `json:"name"`
	Icon string `json:"icon"`
}

func (a *App) handleCreateCategory(w http.ResponseWriter, r *http.Request) {
	var req categoryRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" || len([]rune(req.Name)) > 30 {
		writeError(w, http.StatusBadRequest, "分类名称不能为空且不能超过 30 个字符")
		return
	}
	a.store.mu.Lock()
	defer a.store.mu.Unlock()
	maxOrder := 0
	for _, c := range a.store.data.Categories {
		if strings.EqualFold(c.Name, req.Name) {
			writeError(w, http.StatusConflict, "分类已存在")
			return
		}
		if c.SortOrder > maxOrder {
			maxOrder = c.SortOrder
		}
	}
	cat := Category{ID: newID("cat-"), Name: req.Name, Icon: strings.TrimSpace(req.Icon), SortOrder: maxOrder + 10}
	a.store.data.Categories = append(a.store.data.Categories, cat)
	if err := a.store.saveLocked(); err != nil {
		writeError(w, http.StatusInternalServerError, "保存分类失败")
		return
	}
	writeJSON(w, http.StatusCreated, cat)
}

func (a *App) handleUpdateCategory(w http.ResponseWriter, r *http.Request) {
	var req categoryRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" || len([]rune(req.Name)) > 30 {
		writeError(w, http.StatusBadRequest, "分类名称不能为空且不能超过 30 个字符")
		return
	}
	id := r.PathValue("id")
	a.store.mu.Lock()
	defer a.store.mu.Unlock()
	for _, c := range a.store.data.Categories {
		if c.ID != id && strings.EqualFold(c.Name, req.Name) {
			writeError(w, http.StatusConflict, "分类已存在")
			return
		}
	}
	for i := range a.store.data.Categories {
		if a.store.data.Categories[i].ID == id {
			a.store.data.Categories[i].Name = req.Name
			a.store.data.Categories[i].Icon = strings.TrimSpace(req.Icon)
			if err := a.store.saveLocked(); err != nil {
				writeError(w, http.StatusInternalServerError, "保存分类失败")
				return
			}
			writeJSON(w, http.StatusOK, a.store.data.Categories[i])
			return
		}
	}
	writeError(w, http.StatusNotFound, "分类不存在")
}

func (a *App) handleDeleteCategory(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	a.store.mu.Lock()
	defer a.store.mu.Unlock()
	for i, c := range a.store.data.Categories {
		if c.ID == id {
			a.store.data.Categories = append(a.store.data.Categories[:i], a.store.data.Categories[i+1:]...)
			for j := range a.store.data.Links {
				if a.store.data.Links[j].CategoryID == id {
					a.store.data.Links[j].CategoryID = ""
				}
			}
			if err := a.store.saveLocked(); err != nil {
				writeError(w, http.StatusInternalServerError, "删除分类失败")
				return
			}
			writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
			return
		}
	}
	writeError(w, http.StatusNotFound, "分类不存在")
}

func (a *App) handleUpdateSettings(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Settings      Settings       `json:"settings"`
		SearchEngines []SearchEngine `json:"searchEngines"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.Settings.Theme != "system" && req.Settings.Theme != "light" && req.Settings.Theme != "dark" {
		writeError(w, http.StatusBadRequest, "主题设置不正确")
		return
	}
	if req.Settings.Density != "comfortable" && req.Settings.Density != "compact" {
		writeError(w, http.StatusBadRequest, "布局密度设置不正确")
		return
	}
	req.Settings.Title = strings.TrimSpace(req.Settings.Title)
	if req.Settings.Title == "" {
		req.Settings.Title = "私人导航站"
	}
	seen := map[string]bool{}
	for i := range req.SearchEngines {
		e := &req.SearchEngines[i]
		e.Prefix = strings.ToLower(strings.TrimSpace(e.Prefix))
		e.Name = strings.TrimSpace(e.Name)
		e.Template = strings.TrimSpace(e.Template)
		if e.Prefix == "" || e.Name == "" || !strings.Contains(e.Template, "{q}") || seen[e.Prefix] {
			writeError(w, http.StatusBadRequest, "搜索引擎配置不正确或前缀重复")
			return
		}
		if _, err := normalizeURL(strings.ReplaceAll(e.Template, "{q}", "test")); err != nil {
			writeError(w, http.StatusBadRequest, "搜索引擎网址不正确")
			return
		}
		seen[e.Prefix] = true
	}
	a.store.mu.Lock()
	defer a.store.mu.Unlock()
	a.store.data.Settings = req.Settings
	a.store.data.SearchEngines = req.SearchEngines
	if err := a.store.saveLocked(); err != nil {
		writeError(w, http.StatusInternalServerError, "保存设置失败")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

type exportData struct {
	Version       int            `json:"version"`
	ExportedAt    time.Time      `json:"exportedAt"`
	Reason        string         `json:"reason,omitempty"`
	Categories    []Category     `json:"categories"`
	Links         []Link         `json:"links"`
	SearchEngines []SearchEngine `json:"searchEngines"`
	Settings      Settings       `json:"settings"`
}

func (a *App) handleExport(w http.ResponseWriter, r *http.Request) {
	a.store.mu.Lock()
	defer a.store.mu.Unlock()
	w.Header().Set("Content-Disposition", "attachment; filename=private-nav-export.json")
	writeJSON(w, http.StatusOK, exportData{
		Version: 1, ExportedAt: time.Now(), Categories: sortedCategories(a.store.data.Categories),
		Links: sortedLinks(a.store.data.Links), SearchEngines: a.store.data.SearchEngines, Settings: a.store.data.Settings,
	})
}

var bookmarkRe = regexp.MustCompile(`(?is)<a\s+[^>]*href\s*=\s*["']([^"']+)["'][^>]*>(.*?)</a>`)
var tagRe = regexp.MustCompile(`(?s)<[^>]+>`)

func (a *App) handleImport(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 10<<20)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeError(w, http.StatusBadRequest, "读取导入文件失败")
		return
	}
	mode := r.URL.Query().Get("mode")
	if mode != "replace" {
		mode = "merge"
	}
	a.store.mu.Lock()
	defer a.store.mu.Unlock()
	if err := a.importBytesLocked(mode, body); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "links": len(a.store.data.Links), "categories": len(a.store.data.Categories)})
}

func (a *App) importBytesLocked(mode string, body []byte) error {
	var imported exportData
	if json.Unmarshal(body, &imported) == nil && (len(imported.Links) > 0 || len(imported.Categories) > 0) {
		if mode == "replace" {
			a.store.data.Categories = imported.Categories
			a.store.data.Links = imported.Links
			if len(imported.SearchEngines) > 0 {
				a.store.data.SearchEngines = imported.SearchEngines
			}
			a.store.data.Settings = imported.Settings
		} else {
			categoryIDs := map[string]string{}
			for _, c := range imported.Categories {
				oldID := c.ID
				foundID := ""
				for _, existing := range a.store.data.Categories {
					if strings.EqualFold(existing.Name, c.Name) {
						foundID = existing.ID
						break
					}
				}
				if foundID == "" {
					foundID = newID("cat-")
					c.ID = foundID
					a.store.data.Categories = append(a.store.data.Categories, c)
				}
				categoryIDs[oldID] = foundID
			}
			existingURLs := map[string]bool{}
			for _, l := range a.store.data.Links {
				existingURLs[strings.ToLower(l.URL)] = true
			}
			for _, l := range imported.Links {
				if existingURLs[strings.ToLower(l.URL)] {
					continue
				}
				l.ID = newID("link-")
				if mapped, ok := categoryIDs[l.CategoryID]; ok {
					l.CategoryID = mapped
				}
				if l.CreatedAt.IsZero() {
					l.CreatedAt = time.Now()
				}
				l.UpdatedAt = time.Now()
				a.store.data.Links = append(a.store.data.Links, l)
			}
		}
	} else {
		matches := bookmarkRe.FindAllSubmatch(body, -1)
		if len(matches) == 0 {
			return errors.New("无法识别导入文件，请使用本应用导出的 JSON 或浏览器书签 HTML")
		}
		if mode == "replace" {
			a.store.data.Links = []Link{}
		}
		categoryID := ""
		for _, c := range a.store.data.Categories {
			if c.Name == "导入" {
				categoryID = c.ID
				break
			}
		}
		if categoryID == "" {
			categoryID = newID("cat-")
			a.store.data.Categories = append(a.store.data.Categories, Category{ID: categoryID, Name: "导入", Icon: "↓", SortOrder: 1000})
		}
		existingURLs := map[string]bool{}
		for _, l := range a.store.data.Links {
			existingURLs[strings.ToLower(l.URL)] = true
		}
		for _, m := range matches {
			rawURL := html.UnescapeString(string(m[1]))
			normalized, err := normalizeURL(rawURL)
			if err != nil || existingURLs[strings.ToLower(normalized)] {
				continue
			}
			name := strings.TrimSpace(html.UnescapeString(tagRe.ReplaceAllString(string(m[2]), "")))
			if name == "" {
				if u, err := url.Parse(normalized); err == nil {
					name = u.Host
				}
			}
			now := time.Now()
			a.store.data.Links = append(a.store.data.Links, Link{
				ID: newID("link-"), Name: name, URL: normalized, CategoryID: categoryID,
				Color: "#4f46e5", SortOrder: len(a.store.data.Links)*10 + 10, CreatedAt: now, UpdatedAt: now,
			})
			existingURLs[strings.ToLower(normalized)] = true
		}
	}
	if a.store.data.Categories == nil {
		a.store.data.Categories = []Category{}
	}
	if a.store.data.Links == nil {
		a.store.data.Links = []Link{}
	}
	if err := a.store.saveLocked(); err != nil {
		return errors.New("保存导入数据失败")
	}
	return nil
}

func isPublicIP(ip net.IP) bool {
	return ip != nil && !ip.IsPrivate() && !ip.IsLoopback() && !ip.IsLinkLocalUnicast() &&
		!ip.IsLinkLocalMulticast() && !ip.IsMulticast() && !ip.IsUnspecified()
}

func safeDialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	ips, err := net.DefaultResolver.LookupIP(ctx, "ip", host)
	if err != nil {
		return nil, err
	}
	var lastErr error
	dialer := &net.Dialer{Timeout: 4 * time.Second}
	for _, ip := range ips {
		if !isPublicIP(ip) {
			lastErr = errors.New("目标地址不是公网地址")
			continue
		}
		conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		if err == nil {
			return conn, nil
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = errors.New("无法解析目标地址")
	}
	return nil, lastErr
}

var (
	titleRe        = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)
	descriptionRe  = regexp.MustCompile(`(?is)<meta[^>]+(?:name|property)=["'](?:description|og:description)["'][^>]+content=["']([^"']*)["']`)
	descriptionRe2 = regexp.MustCompile(`(?is)<meta[^>]+content=["']([^"']*)["'][^>]+(?:name|property)=["'](?:description|og:description)["']`)
	iconRe         = regexp.MustCompile(`(?is)<link[^>]+rel=["'][^"']*icon[^"']*["'][^>]+href=["']([^"']+)["']`)
	iconRe2        = regexp.MustCompile(`(?is)<link[^>]+href=["']([^"']+)["'][^>]+rel=["'][^"']*icon[^"']*["']`)
)

func firstMatch(re *regexp.Regexp, s string) string {
	m := re.FindStringSubmatch(s)
	if len(m) < 2 {
		return ""
	}
	return strings.TrimSpace(html.UnescapeString(tagRe.ReplaceAllString(m[1], "")))
}

func (a *App) handleMetadata(w http.ResponseWriter, r *http.Request) {
	var req struct {
		URL string `json:"url"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	meta, err := fetchMetadata(r.Context(), req.URL)
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, meta)
}

func fetchMetadata(ctx context.Context, rawURL string) (map[string]string, error) {
	normalized, err := normalizeURL(rawURL)
	if err != nil {
		return nil, err
	}
	transport := &http.Transport{
		DialContext:         safeDialContext,
		TLSHandshakeTimeout: 4 * time.Second,
	}
	client := &http.Client{
		Timeout: 6 * time.Second, Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("重定向次数过多")
			}
			if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
				return errors.New("不支持的重定向地址")
			}
			return nil
		},
	}
	httpReq, _ := http.NewRequestWithContext(ctx, http.MethodGet, normalized, nil)
	httpReq.Header.Set("User-Agent", "PrivateNav/1.0")
	resp, err := client.Do(httpReq)
	if err != nil {
		return nil, errors.New("无法获取网页信息，可手动填写名称和描述")
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 512<<10))
	if err != nil {
		return nil, errors.New("读取网页信息失败")
	}
	text := string(body)
	title := firstMatch(titleRe, text)
	description := firstMatch(descriptionRe, text)
	if description == "" {
		description = firstMatch(descriptionRe2, text)
	}
	icon := firstMatch(iconRe, text)
	if icon == "" {
		icon = firstMatch(iconRe2, text)
	}
	if icon != "" {
		if base, err := url.Parse(resp.Request.URL.String()); err == nil {
			if ref, err := url.Parse(icon); err == nil {
				icon = base.ResolveReference(ref).String()
			}
		}
	}
	if title == "" {
		if u, err := url.Parse(normalized); err == nil {
			title = u.Host
		}
	}
	return map[string]string{"name": title, "description": description, "iconUrl": icon, "url": resp.Request.URL.String()}, nil
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' https: data:; style-src 'self' 'unsafe-inline'; script-src 'self'; connect-src 'self'; base-uri 'self'; form-action 'self'")
		next.ServeHTTP(w, r)
	})
}

func (a *App) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/me", a.handleMe)
	mux.HandleFunc("POST /api/setup", a.handleSetup)
	mux.HandleFunc("POST /api/login", a.handleLogin)
	mux.HandleFunc("POST /api/logout", a.requireAuth(a.handleLogout))
	mux.HandleFunc("POST /api/change-password", a.requireAuth(a.handleChangePassword))
	mux.HandleFunc("GET /api/state", a.requireAuth(a.handleState))
	mux.HandleFunc("POST /api/links", a.requireAuth(a.handleCreateLink))
	mux.HandleFunc("PUT /api/links/{id}", a.requireAuth(a.handleUpdateLink))
	mux.HandleFunc("DELETE /api/links/{id}", a.requireAuth(a.handleDeleteLink))
	mux.HandleFunc("POST /api/links/{id}/open", a.requireAuth(a.handleOpenLink))
	mux.HandleFunc("GET /api/health-statuses", a.requireAuth(a.handleHealthStatuses))
	mux.HandleFunc("POST /api/links/reorder", a.requireAuth(a.handleReorderLinks))
	mux.HandleFunc("POST /api/categories", a.requireAuth(a.handleCreateCategory))
	mux.HandleFunc("PUT /api/categories/{id}", a.requireAuth(a.handleUpdateCategory))
	mux.HandleFunc("DELETE /api/categories/{id}", a.requireAuth(a.handleDeleteCategory))
	mux.HandleFunc("PUT /api/settings", a.requireAuth(a.handleUpdateSettings))
	mux.HandleFunc("GET /api/export", a.requireAuth(a.handleExport))
	mux.HandleFunc("POST /api/import", a.requireAuth(a.handleImport))
	mux.HandleFunc("POST /api/metadata", a.requireAuth(a.handleMetadata))

	mux.HandleFunc("GET /login", a.handleLoginPage)
	mux.HandleFunc("POST /login", a.handleLoginSubmit)
	mux.HandleFunc("POST /setup", a.handleSetupPage)
	mux.HandleFunc("POST /logout", a.requirePageAuth(a.handleLogoutPage))
	mux.HandleFunc("POST /theme", a.requirePageAuth(a.handleThemePage))
	mux.HandleFunc("GET /{$}", a.requirePageAuth(a.handleHomePage))
	mux.HandleFunc("GET /links/new", a.requirePageAuth(a.handleNewLinkPage))
	mux.HandleFunc("POST /links", a.requirePageAuth(a.handleCreateLinkPage))
	mux.HandleFunc("POST /links/metadata", a.requirePageAuth(a.handleMetadataPage))
	mux.HandleFunc("GET /links/{id}/edit", a.requirePageAuth(a.handleEditLinkPage))
	mux.HandleFunc("POST /links/{id}", a.requirePageAuth(a.handleUpdateLinkPage))
	mux.HandleFunc("POST /links/{id}/metadata", a.requirePageAuth(a.handleMetadataPage))
	mux.HandleFunc("POST /links/{id}/delete", a.requirePageAuth(a.handleDeleteLinkPage))
	mux.HandleFunc("POST /links/{id}/pin", a.requirePageAuth(a.handlePinLinkPage))
	mux.HandleFunc("POST /links/{id}/check", a.requirePageAuth(a.handleCheckLinkPage))
	mux.HandleFunc("GET /links/{id}/open", a.requirePageAuth(a.handleOpenLinkPage))
	mux.HandleFunc("GET /icons/{id}", a.requirePageAuth(a.handleIconPage))
	mux.HandleFunc("GET /bulk", a.requirePageAuth(a.handleBulkPage))
	mux.HandleFunc("POST /bulk", a.requirePageAuth(a.handleBulkActionPage))
	mux.HandleFunc("GET /categories", a.requirePageAuth(a.handleCategoriesPage))
	mux.HandleFunc("POST /categories", a.requirePageAuth(a.handleCreateCategoryPage))
	mux.HandleFunc("POST /categories/{id}", a.requirePageAuth(a.handleUpdateCategoryPage))
	mux.HandleFunc("POST /categories/{id}/delete", a.requirePageAuth(a.handleDeleteCategoryPage))
	mux.HandleFunc("GET /settings", a.requirePageAuth(a.handleSettingsPage))
	mux.HandleFunc("POST /settings", a.requirePageAuth(a.handleUpdateSettingsPage))
	mux.HandleFunc("POST /change-password", a.requirePageAuth(a.handleChangePasswordPage))
	mux.HandleFunc("GET /import-export", a.requirePageAuth(a.handleImportExportPage))
	mux.HandleFunc("POST /import", a.requirePageAuth(a.handleImportPage))
	mux.HandleFunc("GET /export", a.requirePageAuth(a.handleExport))
	mux.HandleFunc("POST /backups", a.requirePageAuth(a.handleCreateBackupPage))
	mux.HandleFunc("GET /backups/{name}/download", a.requirePageAuth(a.handleDownloadBackupPage))
	mux.HandleFunc("POST /backups/{name}/restore", a.requirePageAuth(a.handleRestoreBackupPage))
	mux.HandleFunc("POST /backups/{name}/delete", a.requirePageAuth(a.handleDeleteBackupPage))

	static, err := fs.Sub(webFS, "web")
	if err != nil {
		panic(err)
	}
	fileServer := http.FileServer(http.FS(static))
	assetCache := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Pages reference assets with ?v=<content hash>. A matching
			// version can be cached immutably, so page navigation does
			// not pay a revalidation round trip per asset on slow
			// links; a replaced binary produces a new hash. Requests
			// without the current version still revalidate.
			if r.URL.Query().Get("v") == assetVersion {
				w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			} else {
				w.Header().Set("Cache-Control", "no-cache")
			}
			next.ServeHTTP(w, r)
		})
	}
	mux.Handle("GET /assets/", assetCache(fileServer))
	mux.Handle("GET /icon.svg", assetCache(fileServer))
	mux.Handle("GET /manifest.webmanifest", assetCache(fileServer))
	mux.HandleFunc("GET /favicon.ico", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/icon.svg?v="+assetVersion, http.StatusMovedPermanently)
	})
	// Earlier single-page builds registered a service worker. Serve a
	// self-unregistering worker so browsers that still have the old one
	// drop its caches instead of serving the stale SPA.
	mux.HandleFunc("GET /sw.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Service-Worker-Allowed", "/")
		_, _ = w.Write([]byte("self.addEventListener('install',()=>self.skipWaiting());" +
			"self.addEventListener('activate',e=>{e.waitUntil((async()=>{" +
			"for(const k of await caches.keys())await caches.delete(k);" +
			"await self.registration.unregister();" +
			"const cs=await clients.matchAll({type:'window'});" +
			"cs.forEach(c=>c.navigate(c.url));})())});\n"))
	})
	return securityHeaders(a.authGate(mux))
}

func envBool(name string) bool {
	v, _ := strconv.ParseBool(os.Getenv(name))
	return v
}

func main() {
	addr := flag.String("addr", envOr("NAV_ADDR", ":8080"), "listen address")
	dataPath := flag.String("data", envOr("NAV_DATA", "data/nav.json"), "data file path")
	resetPassword := flag.Bool("reset-password", false, "reset username/password from NAV_USERNAME and NAV_PASSWORD, then exit")
	flag.Parse()

	store, err := loadStore(*dataPath)
	if err != nil {
		log.Fatal(err)
	}
	username := strings.TrimSpace(os.Getenv("NAV_USERNAME"))
	password := os.Getenv("NAV_PASSWORD")
	if *resetPassword {
		if err := validateCredentials(username, password); err != nil {
			log.Fatal("reset password: ", err)
		}
		store.mu.Lock()
		hash, salt, iterations := hashPassword(password)
		store.data.User = &User{Username: username, PasswordHash: hash, Salt: salt, Iterations: iterations}
		store.data.Sessions = map[string]Session{}
		err = store.saveLocked()
		store.mu.Unlock()
		if err != nil {
			log.Fatal(err)
		}
		log.Printf("password reset for user %s", username)
		return
	}
	if store.data.User == nil && username != "" && password != "" {
		if err := validateCredentials(username, password); err != nil {
			log.Fatal("initial account: ", err)
		}
		store.mu.Lock()
		hash, salt, iterations := hashPassword(password)
		store.data.User = &User{Username: username, PasswordHash: hash, Salt: salt, Iterations: iterations}
		err = store.saveLocked()
		store.mu.Unlock()
		if err != nil {
			log.Fatal(err)
		}
		log.Printf("created initial user %s", username)
	}

	app := &App{store: store, cookieSecure: envBool("NAV_COOKIE_SECURE"), attempts: map[string]*loginAttempt{}, healthChecking: map[string]bool{}}
	app.startHealthMonitor(context.Background())
	app.startBackupLoop(context.Background())
	server := &http.Server{
		Addr: *addr, Handler: app.routes(),
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second,
		WriteTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second,
	}
	log.Printf("private-nav listening on %s, data file %s", *addr, *dataPath)
	log.Fatal(server.ListenAndServe())
}

func envOr(name, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(name)); v != "" {
		return v
	}
	return fallback
}
