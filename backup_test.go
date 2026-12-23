package main

import (
	"bytes"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAutomaticBackupBeforeImportantChangeOnly(t *testing.T) {
	app, _ := testApp(t)
	app.store.data.Links = []Link{{ID: "one", Name: "One", URL: "https://example.com"}}
	if err := app.store.saveLocked(); err != nil {
		t.Fatal(err)
	}
	// First save after creating the empty data file snapshots the
	// pre-change state; runtime-only updates must not add more.
	before := len(app.store.listBackupFilesLocked())
	app.store.data.Links[0].ClickCount++
	app.store.data.Links[0].HealthStatus = "online"
	app.store.data.Links[0].HealthCheckedAt = time.Now()
	if err := app.store.saveLocked(); err != nil {
		t.Fatal(err)
	}
	if got := len(app.store.listBackupFilesLocked()); got != before {
		t.Fatalf("runtime update created backup: before=%d after=%d", before, got)
	}

	app.store.data.Links = []Link{}
	if err := app.store.saveLocked(); err != nil {
		t.Fatal(err)
	}
	names := app.store.listBackupFilesLocked()
	if len(names) != before+1 {
		t.Fatalf("deletion did not create pre-change backup: %v", names)
	}
	b, err := os.ReadFile(filepath.Join(app.store.backupDir(), names[0]))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(b, []byte(`"name": "One"`)) {
		t.Fatalf("latest backup does not contain deleted link: %s", b)
	}
	if bytes.Contains(b, []byte("passwordHash")) || bytes.Contains(b, []byte("sessions")) {
		t.Fatalf("backup leaked credentials/session: %s", b)
	}
}

func TestRestoreBackupPreservesUserAndSession(t *testing.T) {
	app, handler := testApp(t)
	rec := formRequest(t, handler, http.MethodPost, "/setup", "username=admin&password=correct+horse+battery+staple", nil)
	cookie := rec.Result().Cookies()[0]
	var csrf string
	for _, sess := range app.store.data.Sessions {
		csrf = sess.CSRFToken
	}

	app.store.mu.Lock()
	app.store.data.Links = []Link{{ID: "keep", Name: "Keep", URL: "https://example.com"}}
	name, err := app.store.createBackupLocked(app.store.data, "manual")
	app.store.data.Links = []Link{}
	_ = app.store.saveLocked()
	app.store.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}

	rec = formRequest(t, handler, http.MethodPost, "/backups/"+name+"/restore", "csrf_token="+csrf, cookie)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("restore status=%d body=%s", rec.Code, rec.Body.String())
	}
	app.store.mu.Lock()
	defer app.store.mu.Unlock()
	if len(app.store.data.Links) != 1 || app.store.data.Links[0].Name != "Keep" {
		t.Fatalf("restore did not bring link back: %+v", app.store.data.Links)
	}
	if app.store.data.User == nil || app.store.data.User.Username != "admin" || len(app.store.data.Sessions) != 1 {
		t.Fatalf("restore changed user/session: user=%+v sessions=%d", app.store.data.User, len(app.store.data.Sessions))
	}
	foundBeforeRestore := false
	for _, backup := range app.store.listBackupsLocked() {
		if backup.Reason == "before-restore" {
			foundBeforeRestore = true
		}
	}
	if !foundBeforeRestore {
		t.Fatal("restore did not create before-restore backup")
	}
}

func TestBackupPrunesToThirty(t *testing.T) {
	app, _ := testApp(t)
	for i := 0; i < maxBackups+3; i++ {
		if _, err := app.store.createBackupLocked(app.store.data, "manual"); err != nil {
			t.Fatal(err)
		}
	}
	if got := len(app.store.listBackupFilesLocked()); got != maxBackups {
		t.Fatalf("backup count=%d want %d", got, maxBackups)
	}
	if strings.Contains(strings.Join(app.store.listBackupFilesLocked(), ","), ".tmp") {
		t.Fatal("temporary backup file remained")
	}
}
