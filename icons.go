package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	iconCacheMaxAge = 30 * 24 * time.Hour
	iconFailureTTL  = time.Hour
	iconMaxBytes    = 512 << 10
)

func iconCacheKey(iconURL string) string {
	sum := sha256.Sum256([]byte(iconURL))
	return hex.EncodeToString(sum[:])
}

func iconSrc(link Link) string {
	if strings.TrimSpace(link.IconURL) == "" {
		return ""
	}
	return "/icons/" + link.ID + "?v=" + iconCacheKey(link.IconURL)[:12]
}

func (s *Store) iconCacheDir() string {
	return filepath.Join(filepath.Dir(s.path), "icons")
}

// handleIconPage serves a link's icon from the local cache, fetching
// and caching it on first use. Browsers therefore load icons from this
// server instead of contacting every linked site on each visit.
func (a *App) handleIconPage(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	a.store.mu.Lock()
	var iconURL string
	for _, link := range a.store.data.Links {
		if link.ID == id {
			iconURL = link.IconURL
		}
	}
	dir := a.store.iconCacheDir()
	a.store.mu.Unlock()
	if strings.TrimSpace(iconURL) == "" {
		http.NotFound(w, r)
		return
	}

	key := iconCacheKey(iconURL)
	dataPath := filepath.Join(dir, key)
	typePath := dataPath + ".type"
	failPath := dataPath + ".fail"

	if stat, err := os.Stat(dataPath); err == nil && time.Since(stat.ModTime()) < iconCacheMaxAge {
		serveCachedIcon(w, r, dataPath, typePath)
		return
	}
	if stat, err := os.Stat(failPath); err == nil && time.Since(stat.ModTime()) < iconFailureTTL {
		// Serve a stale cached copy if we have one; otherwise 404 so
		// the page falls back to the letter tile without retrying
		// the origin on every page load.
		if _, err := os.Stat(dataPath); err == nil {
			serveCachedIcon(w, r, dataPath, typePath)
			return
		}
		http.NotFound(w, r)
		return
	}

	content, contentType, err := fetchIcon(r, iconURL)
	if err != nil {
		_ = os.MkdirAll(dir, 0o700)
		_ = os.WriteFile(failPath, []byte(err.Error()), 0o600)
		if _, statErr := os.Stat(dataPath); statErr == nil {
			serveCachedIcon(w, r, dataPath, typePath)
			return
		}
		http.NotFound(w, r)
		return
	}
	if err := os.MkdirAll(dir, 0o700); err == nil {
		tmp := dataPath + ".tmp"
		if os.WriteFile(tmp, content, 0o600) == nil && os.Rename(tmp, dataPath) == nil {
			_ = os.WriteFile(typePath, []byte(contentType), 0o600)
			_ = os.Remove(failPath)
		}
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "private, max-age=2592000, immutable")
	_, _ = w.Write(content)
}

func serveCachedIcon(w http.ResponseWriter, r *http.Request, dataPath, typePath string) {
	contentType := "image/x-icon"
	if b, err := os.ReadFile(typePath); err == nil && len(b) > 0 {
		contentType = string(b)
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "private, max-age=2592000, immutable")
	http.ServeFile(w, r, dataPath)
}

func fetchIcon(r *http.Request, iconURL string) ([]byte, string, error) {
	normalized, err := normalizeURL(iconURL)
	if err != nil {
		return nil, "", err
	}
	transport := &http.Transport{DialContext: safeDialContext, TLSHandshakeTimeout: 4 * time.Second}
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
	req, _ := http.NewRequestWithContext(r.Context(), http.MethodGet, normalized, nil)
	req.Header.Set("User-Agent", "PrivateNav/1.0")
	resp, err := client.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, "", errors.New("图标获取失败")
	}
	content, err := io.ReadAll(io.LimitReader(resp.Body, iconMaxBytes+1))
	if err != nil || len(content) == 0 || len(content) > iconMaxBytes {
		return nil, "", errors.New("图标过大或为空")
	}
	contentType := resp.Header.Get("Content-Type")
	if i := strings.Index(contentType, ";"); i >= 0 {
		contentType = strings.TrimSpace(contentType[:i])
	}
	if !strings.HasPrefix(contentType, "image/") {
		contentType = http.DetectContentType(content)
	}
	if !strings.HasPrefix(contentType, "image/") {
		return nil, "", errors.New("目标不是图片")
	}
	return content, contentType, nil
}
