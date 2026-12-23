package main

import (
	"fmt"
	"net/http"
	"strings"
)

type bulkLinkView struct {
	Link
	CategoryName string
	SearchText   string
	Duplicate    bool
}

type bulkView struct {
	baseView
	Links      []bulkLinkView
	Categories []Category
	Query      string
	CategoryID string
	Duplicates int
}

func normalizedURL(raw string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(raw)), "/")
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
	links := []bulkLinkView{}
	duplicates := 0
	for _, link := range sortedLinks(a.store.data.Links) {
		categoryName := categoryNames[link.CategoryID]
		if categoryName == "" {
			categoryName = "未分类"
		}
		searchText := strings.ToLower(strings.Join(append([]string{link.Name, link.Description, link.URL, categoryName}, append(link.Tags, link.Aliases...)...), " "))
		duplicate := urlCounts[normalizedURL(link.URL)] > 1
		if duplicate {
			duplicates++
		}
		if categoryID != "" && link.CategoryID != categoryID {
			continue
		}
		if query != "" && !strings.Contains(searchText, query) {
			continue
		}
		links = append(links, bulkLinkView{Link: link, CategoryName: categoryName, SearchText: searchText, Duplicate: duplicate})
	}
	a.store.mu.Unlock()
	renderPage(w, "bulk.html", bulkView{
		baseView: a.base(r, "批量整理", "bulk"), Links: links, Categories: categories,
		Query: r.URL.Query().Get("q"), CategoryID: categoryID, Duplicates: duplicates,
	})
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
	if action == "move" {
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
	if (action == "add-tags" || action == "remove-tags") && len(tags) == 0 {
		a.store.mu.Unlock()
		redirectErr(w, r, "/bulk", "请输入要处理的标签")
		return
	}

	changed := 0
	healthToCheck := []string{}
	if action == "delete" {
		kept := make([]Link, 0, len(a.store.data.Links))
		for _, link := range a.store.data.Links {
			if selected[link.ID] {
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
			switch action {
			case "move":
				link.CategoryID = categoryID
			case "add-tags":
				for _, tag := range tags {
					found := false
					for _, existing := range link.Tags {
						if strings.EqualFold(existing, tag) {
							found = true
						}
					}
					if !found {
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
				link.HealthError = ""
			default:
				a.store.mu.Unlock()
				redirectErr(w, r, "/bulk", "未知批量操作")
				return
			}
			changed++
		}
	}
	if changed == 0 {
		a.store.mu.Unlock()
		redirectErr(w, r, "/bulk", "没有找到所选链接")
		return
	}
	if err := a.store.saveLocked(); err != nil {
		a.store.mu.Unlock()
		redirectErr(w, r, "/bulk", "保存失败")
		return
	}
	a.store.mu.Unlock()
	for _, id := range healthToCheck {
		a.queueHealthCheck(id)
	}
	redirectMsg(w, r, "/bulk", fmt.Sprintf("已处理 %d 个链接，修改前状态已自动备份", changed))
}
