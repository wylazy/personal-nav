package main

import (
	"encoding/json"
	"errors"
	"html/template"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

var pageTemplates = template.Must(template.New("").Funcs(template.FuncMap{
	"join": strings.Join,
}).ParseFS(webFS, "web/templates/*.html"))

type baseView struct {
	PageTitle    string
	ActiveNav    string
	Settings     Settings
	CSRFToken    string
	Username     string
	Flash        string
	Error        string
	AssetVersion string
}

type loginView struct {
	baseView
	SetupRequired bool
}

type linkView struct {
	Link
	CategoryName   string
	EffectiveURL   string
	PublicURL      string
	InternalURL    string
	FirstTag       string
	Letter         string
	SearchText     string
	Index          int
	LastOpenedUnix int64
	Hidden         bool
}

type tabView struct {
	Value string
	Label string
}

type homeView struct {
	baseView
	Links       []linkView
	Tabs        []tabView
	ActiveTab   string
	Query       string
	AddressMode string
	EnginesJSON string
	HasVisible  bool
}

type linkFormView struct {
	baseView
	IsNew      bool
	Link       Link
	Categories []Category
}

type categoriesView struct {
	baseView
	Categories []Category
}

type settingsView struct {
	baseView
	EnginesText string
}

type importExportView struct {
	baseView
}

func (a *App) base(r *http.Request, title, active string) baseView {
	sess, _, _ := a.currentSession(r)
	a.store.mu.Lock()
	settings := a.store.data.Settings
	a.store.mu.Unlock()
	return baseView{
		PageTitle: title, ActiveNav: active, Settings: settings,
		CSRFToken: sess.CSRFToken, Username: sess.Username,
		Flash: r.URL.Query().Get("msg"), Error: r.URL.Query().Get("error"),
		AssetVersion: assetVersion,
	}
}

func renderPage(w http.ResponseWriter, name string, data any) {
	renderPageStatus(w, http.StatusOK, name, data)
}

func renderPageStatus(w http.ResponseWriter, status int, name string, data any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if err := pageTemplates.ExecuteTemplate(w, name, data); err != nil {
		http.Error(w, "页面渲染失败", http.StatusInternalServerError)
	}
}

func (a *App) renderLogin(w http.ResponseWriter, r *http.Request, status int) {
	view := loginView{baseView: a.base(r, "登录", "")}
	a.store.mu.Lock()
	view.SetupRequired = a.store.data.User == nil
	// Never prefill the stored username on the public login page:
	// unauthenticated visitors should not learn the account name.
	view.Username = ""
	a.store.mu.Unlock()
	renderPageStatus(w, status, "login.html", view)
}

// authGate authenticates before routing to any protected page or API.
// Unauthenticated page requests receive the login page directly; API
// requests receive a JSON 401. Only the login/setup endpoints and the
// static assets needed to render the login page are public.
func (a *App) authGate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		public := path == "/login" || path == "/setup" || path == "/api/login" || path == "/api/setup" || path == "/api/me" ||
			path == "/icon.svg" || path == "/favicon.ico" || path == "/sw.js" || path == "/manifest.webmanifest" || strings.HasPrefix(path, "/assets/")
		if public {
			next.ServeHTTP(w, r)
			return
		}
		if _, _, ok := a.currentSession(r); !ok {
			if strings.HasPrefix(path, "/api/") {
				writeError(w, http.StatusUnauthorized, "请先登录")
				return
			}
			a.renderLogin(w, r, http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (a *App) requirePageAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, _, ok := a.currentSession(r); !ok {
			a.renderLogin(w, r, http.StatusUnauthorized)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			sess, _, _ := a.currentSession(r)
			if err := r.ParseMultipartForm(10 << 20); err != nil && !errors.Is(err, http.ErrNotMultipart) {
				http.Error(w, "表单数据过大或格式不正确", http.StatusBadRequest)
				return
			}
			if r.FormValue("csrf_token") != sess.CSRFToken {
				http.Error(w, "CSRF 校验失败，请刷新页面后重试", http.StatusForbidden)
				return
			}
		}
		next(w, r)
	}
}

func redirectMsg(w http.ResponseWriter, r *http.Request, path, msg string) {
	http.Redirect(w, r, path+"?msg="+url.QueryEscape(msg), http.StatusSeeOther)
}

func redirectErr(w http.ResponseWriter, r *http.Request, path, msg string) {
	http.Redirect(w, r, path+"?error="+url.QueryEscape(msg), http.StatusSeeOther)
}

func (a *App) returnHomeAfterAuth(w http.ResponseWriter, r *http.Request, token string) {
	a.setSessionCookie(w, r, token)
	r.AddCookie(&http.Cookie{Name: sessionCookie, Value: token})
	a.handleHomePage(w, r)
}

func (a *App) handleLoginPage(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := a.currentSession(r); ok {
		a.handleHomePage(w, r)
		return
	}
	a.renderLogin(w, r, http.StatusOK)
}

func (a *App) handleSetupPage(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	username := strings.TrimSpace(r.FormValue("username"))
	password := r.FormValue("password")
	if err := validateCredentials(username, password); err != nil {
		redirectErr(w, r, "/login", err.Error())
		return
	}
	a.store.mu.Lock()
	if a.store.data.User != nil {
		a.store.mu.Unlock()
		redirectErr(w, r, "/login", "管理员账号已经创建")
		return
	}
	hash, salt, iterations := hashPassword(password)
	a.store.data.User = &User{Username: username, PasswordHash: hash, Salt: salt, Iterations: iterations}
	token, _ := a.createSessionLocked(username)
	if err := a.store.saveLocked(); err != nil {
		a.store.mu.Unlock()
		redirectErr(w, r, "/login", "保存账号失败")
		return
	}
	a.store.mu.Unlock()
	a.returnHomeAfterAuth(w, r, token)
}

func (a *App) handleLoginSubmit(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	username := strings.TrimSpace(r.FormValue("username"))
	password := r.FormValue("password")
	key := clientIP(r) + "|" + strings.ToLower(username)
	if !a.loginAllowed(key) {
		redirectErr(w, r, "/login", "登录失败次数过多，请 15 分钟后再试")
		return
	}
	a.store.mu.Lock()
	user := a.store.data.User
	if user == nil {
		a.store.mu.Unlock()
		a.renderLogin(w, r, http.StatusOK)
		return
	}
	if user.Username != username || !verifyPassword(user, password) {
		a.store.mu.Unlock()
		a.recordLoginFailure(key)
		redirectErr(w, r, "/login", "用户名或密码不正确")
		return
	}
	a.clearLoginFailures(key)
	token, _ := a.createSessionLocked(user.Username)
	if err := a.store.saveLocked(); err != nil {
		a.store.mu.Unlock()
		redirectErr(w, r, "/login", "创建登录会话失败")
		return
	}
	a.store.mu.Unlock()
	a.returnHomeAfterAuth(w, r, token)
}

func (a *App) handleLogoutPage(w http.ResponseWriter, r *http.Request) {
	_, hash, _ := a.currentSession(r)
	a.store.mu.Lock()
	if hash != "" {
		delete(a.store.data.Sessions, hash)
		_ = a.store.saveLocked()
	}
	a.store.mu.Unlock()
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteLaxMode})
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

func (a *App) handleThemePage(w http.ResponseWriter, r *http.Request) {
	a.store.mu.Lock()
	if a.store.data.Settings.Theme == "dark" {
		a.store.data.Settings.Theme = "light"
	} else {
		a.store.data.Settings.Theme = "dark"
	}
	_ = a.store.saveLocked()
	a.store.mu.Unlock()
	back := r.Referer()
	if back == "" {
		back = "/"
	}
	if u, err := url.Parse(back); err == nil && u.Host == r.Host {
		back = u.RequestURI()
	} else if err != nil || u.Host != "" {
		back = "/"
	}
	http.Redirect(w, r, back, http.StatusSeeOther)
}

func fuzzyMatch(text, query string) bool {
	text = strings.ToLower(text)
	for _, part := range strings.Fields(strings.ToLower(query)) {
		if strings.Contains(text, part) {
			continue
		}
		i := 0
		partRunes := []rune(part)
		for _, ch := range text {
			if i < len(partRunes) && ch == partRunes[i] {
				i++
			}
		}
		if i != len(partRunes) {
			return false
		}
	}
	return true
}

func (a *App) handleHomePage(w http.ResponseWriter, r *http.Request) {
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	tab := r.URL.Query().Get("tab")
	addressMode := r.URL.Query().Get("addressMode")

	a.store.mu.Lock()
	settings := a.store.data.Settings
	categories := sortedCategories(a.store.data.Categories)
	links := sortedLinks(a.store.data.Links)
	engines := append([]SearchEngine(nil), a.store.data.SearchEngines...)
	a.store.mu.Unlock()

	if addressMode != "public" && addressMode != "internal" {
		addressMode = settings.AddressMode
	}
	if parts := strings.Fields(query); len(parts) >= 2 {
		for _, engine := range engines {
			if strings.EqualFold(parts[0], engine.Prefix) {
				target := strings.ReplaceAll(engine.Template, "{q}", url.QueryEscape(strings.Join(parts[1:], " ")))
				http.Redirect(w, r, target, http.StatusSeeOther)
				return
			}
		}
	}

	categoryNames := map[string]string{}
	tabs := []tabView{{Value: "all", Label: "全部"}, {Value: "frequent", Label: "常用"}, {Value: "recent", Label: "最近"}}
	for _, c := range categories {
		categoryNames[c.ID] = c.Name
		tabs = append(tabs, tabView{Value: c.ID, Label: c.Name})
		if tab == c.Name {
			tab = c.ID
		}
	}
	switch tab {
	case "", "全部", "all":
		tab = "all"
	case "常用", "frequent":
		tab = "frequent"
	case "最近", "recent":
		tab = "recent"
	default:
		if _, ok := categoryNames[tab]; !ok {
			tab = "all"
		}
	}
	// Render every link once. Category tabs then switch locally in the
	// browser instead of requesting and re-rendering the whole page.
	views := make([]linkView, 0, len(links))
	for index, l := range links {
		categoryName := categoryNames[l.CategoryID]
		if categoryName == "" {
			categoryName = "未分类"
		}
		searchText := strings.Join(append([]string{l.Name, l.Description, l.URL, l.InternalURL, categoryName}, append(l.Tags, l.Aliases...)...), " ")
		publicURL := l.URL
		internalURL := l.InternalURL
		if internalURL == "" {
			internalURL = publicURL
		}
		effective := publicURL
		if addressMode == "internal" {
			effective = internalURL
		}
		firstTag := ""
		if len(l.Tags) > 0 {
			firstTag = l.Tags[0]
		} else if len(l.Aliases) > 0 {
			firstTag = l.Aliases[0]
		}
		letter := "↗"
		if runes := []rune(l.Name); len(runes) > 0 {
			letter = string(runes[0])
		}
		hidden := !fuzzyMatch(searchText, query)
		switch tab {
		case "all", "frequent":
		case "recent":
			hidden = hidden || l.LastOpenedAt.IsZero()
		default:
			hidden = hidden || l.CategoryID != tab
		}
		var lastOpenedUnix int64
		if !l.LastOpenedAt.IsZero() {
			lastOpenedUnix = l.LastOpenedAt.Unix()
		}
		views = append(views, linkView{
			Link: l, CategoryName: categoryName, EffectiveURL: effective,
			PublicURL: publicURL, InternalURL: internalURL, FirstTag: firstTag,
			Letter: letter, SearchText: strings.ToLower(searchText), Index: index,
			LastOpenedUnix: lastOpenedUnix, Hidden: hidden,
		})
	}
	if tab == "frequent" {
		sort.SliceStable(views, func(i, j int) bool {
			if views[i].Pinned != views[j].Pinned {
				return views[i].Pinned
			}
			if views[i].ClickCount != views[j].ClickCount {
				return views[i].ClickCount > views[j].ClickCount
			}
			return views[i].Index < views[j].Index
		})
	} else if tab == "recent" {
		sort.SliceStable(views, func(i, j int) bool {
			return views[i].LastOpenedUnix > views[j].LastOpenedUnix
		})
	}
	enginesJSON, _ := json.Marshal(engines)
	hasVisible := false
	for _, view := range views {
		if !view.Hidden {
			hasVisible = true
			break
		}
	}
	view := homeView{
		baseView: a.base(r, "导航", "home"), Links: views, Tabs: tabs, ActiveTab: tab,
		Query: query, AddressMode: addressMode, EnginesJSON: string(enginesJSON), HasVisible: hasVisible,
	}
	renderPage(w, "home.html", view)
}

func splitFormList(value string) []string {
	return cleanList(strings.FieldsFunc(value, func(r rune) bool { return r == ',' || r == '，' || r == '\n' }))
}

func linkFromForm(r *http.Request) linkRequest {
	return linkRequest{
		Name: r.FormValue("name"), URL: r.FormValue("url"), InternalURL: r.FormValue("internalUrl"),
		Description: r.FormValue("description"), CategoryID: r.FormValue("categoryId"),
		Tags: splitFormList(r.FormValue("tags")), Aliases: splitFormList(r.FormValue("aliases")),
		Color: r.FormValue("color"), IconURL: r.FormValue("iconUrl"), Pinned: r.FormValue("pinned") == "1",
	}
}

func (a *App) renderLinkForm(w http.ResponseWriter, r *http.Request, link Link, isNew bool, errMsg string) {
	a.store.mu.Lock()
	categories := sortedCategories(a.store.data.Categories)
	a.store.mu.Unlock()
	view := linkFormView{baseView: a.base(r, map[bool]string{true: "添加链接", false: "编辑链接"}[isNew], "new"), IsNew: isNew, Link: link, Categories: categories}
	if errMsg != "" {
		view.Error = errMsg
	}
	renderPage(w, "link_form.html", view)
}

func (a *App) handleNewLinkPage(w http.ResponseWriter, r *http.Request) {
	a.store.mu.Lock()
	categoryID := ""
	if len(a.store.data.Categories) > 0 {
		categoryID = sortedCategories(a.store.data.Categories)[0].ID
	}
	a.store.mu.Unlock()
	a.renderLinkForm(w, r, Link{CategoryID: categoryID, Color: "#4f46e5"}, true, "")
}

func (a *App) handleEditLinkPage(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	a.store.mu.Lock()
	var found *Link
	for i := range a.store.data.Links {
		if a.store.data.Links[i].ID == id {
			copyLink := a.store.data.Links[i]
			found = &copyLink
			break
		}
	}
	a.store.mu.Unlock()
	if found == nil {
		http.NotFound(w, r)
		return
	}
	a.renderLinkForm(w, r, *found, false, "")
}

func (a *App) handleCreateLinkPage(w http.ResponseWriter, r *http.Request) {
	req := linkFromForm(r)
	a.store.mu.Lock()
	defer a.store.mu.Unlock()
	if err := a.validateLinkRequest(&req); err != nil {
		link := Link{Name: req.Name, URL: req.URL, InternalURL: req.InternalURL, Description: req.Description, CategoryID: req.CategoryID, Tags: req.Tags, Aliases: req.Aliases, Color: req.Color, IconURL: req.IconURL, Pinned: req.Pinned}
		a.store.mu.Unlock()
		a.renderLinkForm(w, r, link, true, err.Error())
		a.store.mu.Lock()
		return
	}
	maxOrder := 0
	for _, l := range a.store.data.Links {
		if l.SortOrder > maxOrder {
			maxOrder = l.SortOrder
		}
	}
	now := time.Now()
	a.store.data.Links = append(a.store.data.Links, Link{
		ID: newID("link-"), Name: req.Name, URL: req.URL, InternalURL: req.InternalURL,
		Description: req.Description, CategoryID: req.CategoryID, Tags: req.Tags, Aliases: req.Aliases,
		Color: req.Color, IconURL: req.IconURL, Pinned: req.Pinned, SortOrder: maxOrder + 10,
		CreatedAt: now, UpdatedAt: now,
	})
	if err := a.store.saveLocked(); err != nil {
		redirectErr(w, r, "/links/new", "保存链接失败")
		return
	}
	redirectMsg(w, r, "/", "链接已添加")
}

func (a *App) handleUpdateLinkPage(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	req := linkFromForm(r)
	a.store.mu.Lock()
	defer a.store.mu.Unlock()
	if err := a.validateLinkRequest(&req); err != nil {
		link := Link{ID: id, Name: req.Name, URL: req.URL, InternalURL: req.InternalURL, Description: req.Description, CategoryID: req.CategoryID, Tags: req.Tags, Aliases: req.Aliases, Color: req.Color, IconURL: req.IconURL, Pinned: req.Pinned}
		a.store.mu.Unlock()
		a.renderLinkForm(w, r, link, false, err.Error())
		a.store.mu.Lock()
		return
	}
	for i := range a.store.data.Links {
		if a.store.data.Links[i].ID == id {
			l := &a.store.data.Links[i]
			l.Name, l.URL, l.InternalURL = req.Name, req.URL, req.InternalURL
			l.Description, l.CategoryID = req.Description, req.CategoryID
			l.Tags, l.Aliases, l.Color, l.IconURL, l.Pinned = req.Tags, req.Aliases, req.Color, req.IconURL, req.Pinned
			l.UpdatedAt = time.Now()
			if err := a.store.saveLocked(); err != nil {
				redirectErr(w, r, "/links/"+id+"/edit", "保存链接失败")
				return
			}
			redirectMsg(w, r, "/", "链接已保存")
			return
		}
	}
	http.NotFound(w, r)
}

func (a *App) handleDeleteLinkPage(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	a.store.mu.Lock()
	defer a.store.mu.Unlock()
	for i, l := range a.store.data.Links {
		if l.ID == id {
			a.store.data.Links = append(a.store.data.Links[:i], a.store.data.Links[i+1:]...)
			_ = a.store.saveLocked()
			break
		}
	}
	redirectMsg(w, r, "/", "链接已删除")
}

func (a *App) handlePinLinkPage(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	a.store.mu.Lock()
	for i := range a.store.data.Links {
		if a.store.data.Links[i].ID == id {
			a.store.data.Links[i].Pinned = !a.store.data.Links[i].Pinned
			break
		}
	}
	_ = a.store.saveLocked()
	a.store.mu.Unlock()
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (a *App) handleOpenLinkPage(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	mode := r.URL.Query().Get("addressMode")
	a.store.mu.Lock()
	defer a.store.mu.Unlock()
	for i := range a.store.data.Links {
		if a.store.data.Links[i].ID == id {
			a.store.data.Links[i].ClickCount++
			a.store.data.Links[i].LastOpenedAt = time.Now()
			_ = a.store.saveLocked()
			target := a.store.data.Links[i].URL
			if mode == "internal" && a.store.data.Links[i].InternalURL != "" {
				target = a.store.data.Links[i].InternalURL
			}
			http.Redirect(w, r, target, http.StatusSeeOther)
			return
		}
	}
	http.NotFound(w, r)
}

func (a *App) handleMetadataPage(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	req := linkFromForm(r)
	link := Link{ID: id, Name: req.Name, URL: req.URL, InternalURL: req.InternalURL, Description: req.Description, CategoryID: req.CategoryID, Tags: req.Tags, Aliases: req.Aliases, Color: req.Color, IconURL: req.IconURL, Pinned: req.Pinned}
	meta, err := fetchMetadata(r.Context(), req.URL)
	if err != nil {
		a.renderLinkForm(w, r, link, id == "", err.Error())
		return
	}
	if link.Name == "" {
		link.Name = meta["name"]
	}
	if link.Description == "" {
		link.Description = meta["description"]
	}
	if link.IconURL == "" {
		link.IconURL = meta["iconUrl"]
	}
	if meta["url"] != "" {
		link.URL = meta["url"]
	}
	a.renderLinkForm(w, r, link, id == "", "")
}

func (a *App) handleCategoriesPage(w http.ResponseWriter, r *http.Request) {
	a.store.mu.Lock()
	categories := sortedCategories(a.store.data.Categories)
	a.store.mu.Unlock()
	renderPage(w, "categories.html", categoriesView{baseView: a.base(r, "分类管理", "categories"), Categories: categories})
}

func (a *App) handleCreateCategoryPage(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.FormValue("name"))
	icon := strings.TrimSpace(r.FormValue("icon"))
	if name == "" || len([]rune(name)) > 30 {
		redirectErr(w, r, "/categories", "分类名称不能为空且不能超过 30 个字符")
		return
	}
	a.store.mu.Lock()
	defer a.store.mu.Unlock()
	maxOrder := 0
	for _, c := range a.store.data.Categories {
		if strings.EqualFold(c.Name, name) {
			redirectErr(w, r, "/categories", "分类已存在")
			return
		}
		if c.SortOrder > maxOrder {
			maxOrder = c.SortOrder
		}
	}
	a.store.data.Categories = append(a.store.data.Categories, Category{ID: newID("cat-"), Name: name, Icon: icon, SortOrder: maxOrder + 10})
	if err := a.store.saveLocked(); err != nil {
		redirectErr(w, r, "/categories", "保存分类失败")
		return
	}
	redirectMsg(w, r, "/categories", "分类已添加")
}

func (a *App) handleUpdateCategoryPage(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	name := strings.TrimSpace(r.FormValue("name"))
	icon := strings.TrimSpace(r.FormValue("icon"))
	if name == "" || len([]rune(name)) > 30 {
		redirectErr(w, r, "/categories", "分类名称不能为空且不能超过 30 个字符")
		return
	}
	a.store.mu.Lock()
	defer a.store.mu.Unlock()
	for _, c := range a.store.data.Categories {
		if c.ID != id && strings.EqualFold(c.Name, name) {
			redirectErr(w, r, "/categories", "分类已存在")
			return
		}
	}
	for i := range a.store.data.Categories {
		if a.store.data.Categories[i].ID == id {
			a.store.data.Categories[i].Name = name
			a.store.data.Categories[i].Icon = icon
			_ = a.store.saveLocked()
			redirectMsg(w, r, "/categories", "分类已保存")
			return
		}
	}
	http.NotFound(w, r)
}

func (a *App) handleDeleteCategoryPage(w http.ResponseWriter, r *http.Request) {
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
			_ = a.store.saveLocked()
			break
		}
	}
	redirectMsg(w, r, "/categories", "分类已删除")
}

func enginesText(engines []SearchEngine) string {
	lines := make([]string, 0, len(engines))
	for _, e := range engines {
		lines = append(lines, e.Prefix+"|"+e.Name+"|"+e.Template)
	}
	return strings.Join(lines, "\n")
}

func parseEnginesText(text string) ([]SearchEngine, error) {
	engines := []SearchEngine{}
	seen := map[string]bool{}
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, "|", 3)
		if len(parts) != 3 {
			return nil, errors.New("搜索引擎配置格式不正确")
		}
		engine := SearchEngine{Prefix: strings.ToLower(strings.TrimSpace(parts[0])), Name: strings.TrimSpace(parts[1]), Template: strings.TrimSpace(parts[2])}
		if engine.Prefix == "" || engine.Name == "" || !strings.Contains(engine.Template, "{q}") || seen[engine.Prefix] {
			return nil, errors.New("搜索引擎配置不正确或前缀重复")
		}
		if _, err := normalizeURL(strings.ReplaceAll(engine.Template, "{q}", "test")); err != nil {
			return nil, errors.New("搜索引擎网址不正确")
		}
		seen[engine.Prefix] = true
		engines = append(engines, engine)
	}
	return engines, nil
}

func (a *App) handleSettingsPage(w http.ResponseWriter, r *http.Request) {
	a.store.mu.Lock()
	engines := append([]SearchEngine(nil), a.store.data.SearchEngines...)
	a.store.mu.Unlock()
	renderPage(w, "settings.html", settingsView{baseView: a.base(r, "设置", "settings"), EnginesText: enginesText(engines)})
}

func (a *App) handleUpdateSettingsPage(w http.ResponseWriter, r *http.Request) {
	settings := Settings{
		Title: strings.TrimSpace(r.FormValue("title")), Theme: r.FormValue("theme"),
		Density: r.FormValue("density"), AddressMode: r.FormValue("addressMode"),
	}
	if settings.Title == "" {
		settings.Title = "私人导航站"
	}
	if settings.Theme != "system" && settings.Theme != "light" && settings.Theme != "dark" {
		redirectErr(w, r, "/settings", "主题设置不正确")
		return
	}
	if settings.Density != "comfortable" && settings.Density != "compact" {
		redirectErr(w, r, "/settings", "布局设置不正确")
		return
	}
	if settings.AddressMode != "public" && settings.AddressMode != "internal" {
		redirectErr(w, r, "/settings", "地址模式设置不正确")
		return
	}
	engines, err := parseEnginesText(r.FormValue("searchEngines"))
	if err != nil {
		redirectErr(w, r, "/settings", err.Error())
		return
	}
	a.store.mu.Lock()
	a.store.data.Settings = settings
	a.store.data.SearchEngines = engines
	err = a.store.saveLocked()
	a.store.mu.Unlock()
	if err != nil {
		redirectErr(w, r, "/settings", "保存设置失败")
		return
	}
	redirectMsg(w, r, "/settings", "设置已保存")
}

func (a *App) handleChangePasswordPage(w http.ResponseWriter, r *http.Request) {
	current := r.FormValue("currentPassword")
	next := r.FormValue("newPassword")
	if len(next) < 8 || len(next) > 256 {
		redirectErr(w, r, "/settings", "新密码长度至少为 8 个字符")
		return
	}
	_, currentHash, _ := a.currentSession(r)
	a.store.mu.Lock()
	defer a.store.mu.Unlock()
	if !verifyPassword(a.store.data.User, current) {
		redirectErr(w, r, "/settings", "当前密码不正确")
		return
	}
	hash, salt, iterations := hashPassword(next)
	a.store.data.User.PasswordHash = hash
	a.store.data.User.Salt = salt
	a.store.data.User.Iterations = iterations
	for hashKey := range a.store.data.Sessions {
		if hashKey != currentHash {
			delete(a.store.data.Sessions, hashKey)
		}
	}
	if err := a.store.saveLocked(); err != nil {
		redirectErr(w, r, "/settings", "保存新密码失败")
		return
	}
	redirectMsg(w, r, "/settings", "密码已修改，其他设备已退出登录")
}

func (a *App) handleImportExportPage(w http.ResponseWriter, r *http.Request) {
	renderPage(w, "import_export.html", importExportView{baseView: a.base(r, "导入导出", "import")})
}

func (a *App) handleImportPage(w http.ResponseWriter, r *http.Request) {
	file, _, err := r.FormFile("file")
	if err != nil {
		redirectErr(w, r, "/import-export", "请选择要导入的文件")
		return
	}
	defer file.Close()
	body, err := io.ReadAll(io.LimitReader(file, 10<<20))
	if err != nil {
		redirectErr(w, r, "/import-export", "读取导入文件失败")
		return
	}
	mode := r.FormValue("mode")
	if mode != "replace" {
		mode = "merge"
	}
	a.store.mu.Lock()
	err = a.importBytesLocked(mode, body)
	count := len(a.store.data.Links)
	a.store.mu.Unlock()
	if err != nil {
		redirectErr(w, r, "/import-export", err.Error())
		return
	}
	redirectMsg(w, r, "/import-export", "导入完成，当前共有 "+itoa(count)+" 个链接")
}

func itoa(v int) string {
	if v == 0 {
		return "0"
	}
	digits := []byte{}
	for v > 0 {
		digits = append([]byte{byte('0' + v%10)}, digits...)
		v /= 10
	}
	return string(digits)
}
