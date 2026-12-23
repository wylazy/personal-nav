package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

const maxBackups = 30

var backupNameRe = regexp.MustCompile(`^nav-\d{8}-\d{6}-(?:\d{9}-)?[a-z-]+(?:-\d+)?\.json$`)

type backupInfo struct {
	Name       string
	CreatedAt  time.Time
	Reason     string
	LinkCount  int
	CategoryN  int
	Size       int64
	SizeText   string
	CreatedTxt string
}

func (s *Store) backupDir() string {
	return filepath.Join(filepath.Dir(s.path), "backups")
}

func exportFromData(data Data, reason string) exportData {
	categories := sortedCategories(data.Categories)
	links := sortedLinks(data.Links)
	if categories == nil {
		categories = []Category{}
	}
	if links == nil {
		links = []Link{}
	}
	engines := append([]SearchEngine(nil), data.SearchEngines...)
	if engines == nil {
		engines = []SearchEngine{}
	}
	return exportData{
		Version: 1, ExportedAt: time.Now(), Reason: reason,
		Categories: categories, Links: links, SearchEngines: engines, Settings: data.Settings,
	}
}

// importantFingerprint identifies user-managed content. Click counts,
// health-check results, sessions and credentials deliberately do not
// participate, so frequent runtime updates do not create snapshots.
func importantFingerprint(data Data) string {
	exported := exportFromData(data, "")
	exported.ExportedAt = time.Time{}
	for i := range exported.Links {
		exported.Links[i].ClickCount = 0
		exported.Links[i].LastOpenedAt = time.Time{}
		exported.Links[i].HealthStatus = ""
		exported.Links[i].HealthLatencyMS = 0
		exported.Links[i].HealthStatusCode = 0
		exported.Links[i].HealthCheckedAt = time.Time{}
		exported.Links[i].HealthError = ""
	}
	b, _ := json.Marshal(exported)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// backupBeforeImportantChangeLocked snapshots the data currently on
// disk when the pending save changes user-managed content. Keeping the
// pre-change state is what makes an accidental deletion recoverable.
func (s *Store) backupBeforeImportantChangeLocked() {
	if s.suppressBackup {
		return
	}
	b, err := os.ReadFile(s.path)
	if err != nil {
		return
	}
	var existing Data
	if json.Unmarshal(b, &existing) != nil {
		return
	}
	if importantFingerprint(existing) == importantFingerprint(s.data) {
		return
	}
	if _, err := s.createBackupLocked(existing, "before-change"); err != nil {
		log.Printf("automatic backup failed: %v", err)
	}
}

func (s *Store) createBackupLocked(data Data, reason string) (string, error) {
	dir := s.backupDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	now := time.Now()
	name := fmt.Sprintf("nav-%s-%09d-%s.json", now.Format("20060102-150405"), now.Nanosecond(), reason)
	// Avoid overwriting another snapshot created in the same second.
	for i := 2; ; i++ {
		if _, err := os.Stat(filepath.Join(dir, name)); errors.Is(err, os.ErrNotExist) {
			break
		}
		name = fmt.Sprintf("nav-%s-%09d-%s-%d.json", now.Format("20060102-150405"), now.Nanosecond(), reason, i)
	}
	exported := exportFromData(data, reason)
	exported.ExportedAt = now
	b, err := json.MarshalIndent(exported, "", "  ")
	if err != nil {
		return "", err
	}
	tmp := filepath.Join(dir, name+".tmp")
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, filepath.Join(dir, name)); err != nil {
		return "", err
	}
	s.pruneBackupsLocked()
	return name, nil
}

func (s *Store) listBackupFilesLocked() []string {
	entries, err := os.ReadDir(s.backupDir())
	if err != nil {
		return nil
	}
	names := []string{}
	for _, entry := range entries {
		if !entry.IsDir() && backupNameRe.MatchString(entry.Name()) {
			names = append(names, entry.Name())
		}
	}
	sort.Slice(names, func(i, j int) bool {
		left, leftErr := os.Stat(filepath.Join(s.backupDir(), names[i]))
		right, rightErr := os.Stat(filepath.Join(s.backupDir(), names[j]))
		if leftErr == nil && rightErr == nil && !left.ModTime().Equal(right.ModTime()) {
			return left.ModTime().After(right.ModTime())
		}
		return names[i] > names[j]
	})
	return names
}

func (s *Store) pruneBackupsLocked() {
	names := s.listBackupFilesLocked()
	if len(names) <= maxBackups {
		return
	}
	for _, name := range names[maxBackups:] {
		_ = os.Remove(filepath.Join(s.backupDir(), name))
	}
}

func (s *Store) listBackupsLocked() []backupInfo {
	infos := []backupInfo{}
	for _, name := range s.listBackupFilesLocked() {
		path := filepath.Join(s.backupDir(), name)
		stat, err := os.Stat(path)
		if err != nil {
			continue
		}
		info := backupInfo{Name: name, Size: stat.Size(), CreatedAt: stat.ModTime()}
		if b, err := os.ReadFile(path); err == nil {
			var exported exportData
			if json.Unmarshal(b, &exported) == nil {
				info.Reason = exported.Reason
				info.LinkCount = len(exported.Links)
				info.CategoryN = len(exported.Categories)
				if !exported.ExportedAt.IsZero() {
					info.CreatedAt = exported.ExportedAt
				}
			}
		}
		info.CreatedTxt = info.CreatedAt.Format("2006-01-02 15:04:05")
		if info.Size < 1024 {
			info.SizeText = fmt.Sprintf("%d B", info.Size)
		} else {
			info.SizeText = fmt.Sprintf("%.1f KB", float64(info.Size)/1024)
		}
		infos = append(infos, info)
	}
	return infos
}

func (a *App) ensureDailyBackup() {
	a.store.mu.Lock()
	defer a.store.mu.Unlock()
	today := time.Now().Format("20060102")
	for _, name := range a.store.listBackupFilesLocked() {
		if strings.HasPrefix(name, "nav-"+today+"-") {
			return
		}
	}
	if _, err := a.store.createBackupLocked(a.store.data, "daily"); err != nil {
		log.Printf("daily backup failed: %v", err)
	}
}

func (a *App) startBackupLoop(ctx context.Context) {
	a.ensureDailyBackup()
	go func() {
		ticker := time.NewTicker(time.Hour)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				a.ensureDailyBackup()
			}
		}
	}()
}

func validBackupName(name string) bool {
	return backupNameRe.MatchString(name) && filepath.Base(name) == name
}

func (a *App) handleCreateBackupPage(w http.ResponseWriter, r *http.Request) {
	a.store.mu.Lock()
	_, err := a.store.createBackupLocked(a.store.data, "manual")
	a.store.mu.Unlock()
	if err != nil {
		redirectErr(w, r, "/import-export", "创建备份失败")
		return
	}
	redirectMsg(w, r, "/import-export", "备份已创建")
}

func (a *App) handleDownloadBackupPage(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !validBackupName(name) {
		http.NotFound(w, r)
		return
	}
	a.store.mu.Lock()
	path := filepath.Join(a.store.backupDir(), name)
	a.store.mu.Unlock()
	w.Header().Set("Content-Disposition", "attachment; filename="+name)
	http.ServeFile(w, r, path)
}

func (a *App) handleDeleteBackupPage(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !validBackupName(name) {
		http.NotFound(w, r)
		return
	}
	a.store.mu.Lock()
	err := os.Remove(filepath.Join(a.store.backupDir(), name))
	a.store.mu.Unlock()
	if err != nil {
		redirectErr(w, r, "/import-export", "删除备份失败")
		return
	}
	redirectMsg(w, r, "/import-export", "备份已删除")
}

func (a *App) handleRestoreBackupPage(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !validBackupName(name) {
		http.NotFound(w, r)
		return
	}
	a.store.mu.Lock()
	defer a.store.mu.Unlock()
	b, err := os.ReadFile(filepath.Join(a.store.backupDir(), name))
	if err != nil {
		redirectErr(w, r, "/import-export", "备份文件不存在")
		return
	}
	var exported exportData
	if err := json.Unmarshal(b, &exported); err != nil || exported.Version > 1 {
		redirectErr(w, r, "/import-export", "备份文件损坏或版本不兼容，未恢复")
		return
	}
	if exported.Categories == nil {
		exported.Categories = []Category{}
	}
	if exported.Links == nil {
		exported.Links = []Link{}
	}
	if exported.SearchEngines == nil {
		exported.SearchEngines = []SearchEngine{}
	}
	if exported.Settings.Title == "" {
		exported.Settings.Title = "私人导航站"
	}
	if exported.Settings.Theme == "" {
		exported.Settings.Theme = "system"
	}
	if exported.Settings.Density == "" {
		exported.Settings.Density = "comfortable"
	}
	// Always keep a way back from the restore itself.
	if _, err := a.store.createBackupLocked(a.store.data, "before-restore"); err != nil {
		redirectErr(w, r, "/import-export", "恢复前备份失败，未恢复")
		return
	}
	a.store.data.Categories = exported.Categories
	a.store.data.Links = exported.Links
	a.store.data.SearchEngines = exported.SearchEngines
	a.store.data.Settings = exported.Settings
	a.store.suppressBackup = true
	err = a.store.saveLocked()
	a.store.suppressBackup = false
	if err != nil {
		redirectErr(w, r, "/import-export", "恢复失败，当前数据未保存")
		return
	}
	redirectMsg(w, r, "/import-export", "备份已恢复，账号和登录状态保持不变")
}
