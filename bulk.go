package main

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// uncategorizedFilter is the form value standing for links whose
// CategoryID is empty, so "no category" stays distinct from
// "no filter / no target chosen".
const uncategorizedFilter = "__uncategorized__"

type bulkLinkView struct {
	Link
	CategoryName string
	SearchText   string
	Duplicate    bool
	Hidden       bool
}

type bulkView struct {
	baseView
	Links      []bulkLinkView
	Categories []Category
	Query      string
	CategoryID string
	Duplicates int
	Visible    int
}

// normalizedURL canonicalizes a URL for duplicate detection: scheme and
// host are case-insensitive, default ports and fragments do not make a
// different page, and a trailing slash on the path is ignored. Path and
// query case is preserved because servers may treat it as significant.
func normalizedURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return strings.TrimSuffix(strings.ToLower(trimmed), "/")
	}
	parsed.Scheme = strings.ToLower(parsed.Scheme)
	parsed.Host = strings.ToLower(parsed.Host)
	if (parsed.Scheme == "http" && parsed.Port() == "80") ||
		(parsed.Scheme == "https" && parsed.Port() == "443") {
		parsed.Host = parsed.Hostname()
	}
	parsed.Fragment = ""
	parsed.RawFragment = ""
	if len(parsed.Path) > 1 {
		parsed.Path = strings.TrimSuffix(parsed.Path, "/")
	} else if parsed.Path == "/" {
		parsed.Path = ""
	}
	return parsed.String()
}

func (a *App) handleBulkPage(w http.ResponseWriter, r *http.Request) {
	query := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	categoryID := r.URL.Query().Get("category")
	a.store.mu.Lock()
	categories := sortedCategories(a.store.data.Categories)
	categoryNames := map[string]string{}
	for _, category := range categories {
		categoryNames[category.ID] = category.Name
	}
	urlCounts := map[string]int{}
	for _, link := range a.store.data.Links {
		urlCounts[normalizedURL(link.URL)]++
	}
	// Render every link once, marking non-matching rows hidden, so the
	// browser can widen or clear the filter locally without another
	// server round trip (same approach as the home page).
	links := []bulkLinkView{}
	duplicates := 0
	visible := 0
	for _, link := range sortedLinks(a.store.data.Links) {
		categoryName := categoryNames[link.CategoryID]
		if categoryName == "" {
			categoryName = "未分类"
		}
		searchText := strings.ToLower(searchTextWithPinyin(append([]string{link.Name, link.Description, link.URL, categoryName}, append(link.Tags, link.Aliases...)...)))
		duplicate := urlCounts[normalizedURL(link.URL)] > 1
		if duplicate {
			duplicates++
		}
		hidden := false
		if categoryID == uncategorizedFilter {
			hidden = link.CategoryID != ""
		} else if categoryID != "" && link.CategoryID != categoryID {
			hidden = true
		}
		if query != "" && !strings.Contains(searchText, query) {
			hidden = true
		}
		if !hidden {
			visible++
		}
		links = append(links, bulkLinkView{Link: link, CategoryName: categoryName, SearchText: searchText, Duplicate: duplicate, Hidden: hidden})
	}
	a.store.mu.Unlock()
	renderPage(w, "bulk.html", bulkView{
		baseView: a.base(r, "批量整理", "bulk"), Links: links, Categories: categories,
		Query: r.URL.Query().Get("q"), CategoryID: categoryID, Duplicates: duplicates, Visible: visible,
	})
}

func cloneLinks(links []Link) []Link {
	cloned := make([]Link, len(links))
	for i, link := range links {
		cloned[i] = link
		cloned[i].Tags = append([]string(nil), link.Tags...)
		cloned[i].Aliases = append([]string(nil), link.Aliases...)
	}
	return cloned
}

func (a *App) handleBulkActionPage(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		redirectErr(w, r, "/bulk", "表单解析失败")
		return
	}
	selected := map[string]bool{}
	for _, id := range r.Form["ids"] {
		selected[id] = true
	}
	if len(selected) == 0 {
		redirectErr(w, r, "/bulk", "请先选择至少一个链接")
		return
	}
	action := r.FormValue("action")
	categoryID := r.FormValue("categoryId")
	tags := splitFormList(r.FormValue("tags"))

	a.store.mu.Lock()
	targetCategoryID := categoryID
	if action == "move" {
		if categoryID == uncategorizedFilter {
			targetCategoryID = ""
		} else {
			valid := false
			for _, category := range a.store.data.Categories {
				if category.ID == categoryID {
					valid = true
				}
			}
			if !valid {
				a.store.mu.Unlock()
				redirectErr(w, r, "/bulk", "请选择有效的目标分类")
				return
			}
		}
	}
	if (action == "add-tags" || action == "remove-tags") && len(tags) == 0 {
		a.store.mu.Unlock()
		redirectErr(w, r, "/bulk", "请输入要处理的标签")
		return
	}
	switch action {
	case "move", "add-tags", "remove-tags", "pin", "unpin", "health-on", "health-off", "delete":
	default:
		a.store.mu.Unlock()
		redirectErr(w, r, "/bulk", "未知批量操作")
		return
	}

	// Keep the pre-change state so a failed backup or save can roll the
	// in-memory data back instead of diverging from disk.
	previousLinks := cloneLinks(a.store.data.Links)
	changed := 0
	found := 0
	healthToCheck := []string{}
	if action == "delete" {
		kept := make([]Link, 0, len(a.store.data.Links))
		for _, link := range a.store.data.Links {
			if selected[link.ID] {
				found++
				changed++
			} else {
				kept = append(kept, link)
			}
		}
		a.store.data.Links = kept
	} else {
		for i := range a.store.data.Links {
			link := &a.store.data.Links[i]
			if !selected[link.ID] {
				continue
			}
			found++
			before := *link
			before.Tags = append([]string(nil), link.Tags...)
			switch action {
			case "move":
				link.CategoryID = targetCategoryID
			case "add-tags":
				for _, tag := range tags {
					exists := false
					for _, existing := range link.Tags {
						if strings.EqualFold(existing, tag) {
							exists = true
						}
					}
					if !exists {
						link.Tags = append(link.Tags, tag)
					}
				}
			case "remove-tags":
				kept := []string{}
				for _, existing := range link.Tags {
					remove := false
					for _, tag := range tags {
						if strings.EqualFold(existing, tag) {
							remove = true
						}
					}
					if !remove {
						kept = append(kept, existing)
					}
				}
				link.Tags = kept
			case "pin":
				link.Pinned = true
			case "unpin":
				link.Pinned = false
			case "health-on":
				link.MonitorEnabled = true
				if link.MonitorIntervalMinutes == 0 {
					link.MonitorIntervalMinutes = 5
				}
				if link.MonitorTimeoutSeconds == 0 {
					link.MonitorTimeoutSeconds = 5
				}
				healthToCheck = append(healthToCheck, link.ID)
			case "health-off":
				link.MonitorEnabled = false
				link.HealthStatus = ""
				link.HealthLatencyMS = 0
				link.HealthStatusCode = 0
				link.HealthCheckedAt = time.Time{}
				link.HealthError = ""
			}
			if fmt.Sprintf("%+v", before) != fmt.Sprintf("%+v", *link) {
				changed++
			}
		}
	}
	if found == 0 {
		a.store.data.Links = previousLinks
		a.store.mu.Unlock()
		redirectErr(w, r, "/bulk", "没有找到所选链接")
		return
	}
	if changed == 0 {
		a.store.data.Links = previousLinks
		a.store.mu.Unlock()
		for _, id := range healthToCheck {
			a.queueHealthCheck(id)
		}
		if action == "health-on" {
			redirectMsg(w, r, "/bulk", fmt.Sprintf("所选 %d 个链接已开启检测，已触发立即检测", found))
		} else {
			redirectMsg(w, r, "/bulk", "所选链接无需修改")
		}
		return
	}
	// The page promises a pre-change snapshot. Create it explicitly and
	// abort the whole action if it cannot be written, rather than
	// proceeding (especially with a delete) and only logging the failure.
	previousData := a.store.data
	previousData.Links = previousLinks
	if _, err := a.store.createBackupLocked(previousData, "before-change"); err != nil {
		a.store.data.Links = previousLinks
		a.store.mu.Unlock()
		redirectErr(w, r, "/bulk", "修改前自动备份失败，未执行批量操作")
		return
	}
	a.store.suppressBackup = true
	err := a.store.saveLocked()
	a.store.suppressBackup = false
	if err != nil {
		a.store.data.Links = previousLinks
		a.store.mu.Unlock()
		redirectErr(w, r, "/bulk", "保存失败，未执行批量操作")
		return
	}
	a.store.mu.Unlock()
	for _, id := range healthToCheck {
		a.queueHealthCheck(id)
	}
	redirectMsg(w, r, "/bulk", fmt.Sprintf("已处理 %d 个链接，修改前状态已自动备份", changed))
}
