package watcher

import (
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/fsnotify/fsnotify"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

// The quota history recorder keeps quota-history.db beside kv.db in the auth
// directory; the watcher must never treat it as an auth file.
func TestHandleEventIgnoresQuotaHistoryStoreInAuthDir(t *testing.T) {
	tmpDir := t.TempDir()
	authDir := filepath.Join(tmpDir, "auth")
	if err := os.MkdirAll(authDir, 0o755); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(tmpDir, "config.yaml")
	if err := os.WriteFile(configPath, []byte("auth_dir: "+authDir+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var reloads int32
	w := &Watcher{
		authDir:        authDir,
		configPath:     configPath,
		lastAuthHashes: make(map[string]string),
		reloadCallback: func(*config.Config) { atomic.AddInt32(&reloads, 1) },
	}
	w.SetConfig(&config.Config{AuthDir: authDir})

	for _, op := range []fsnotify.Op{fsnotify.Create, fsnotify.Write, fsnotify.Rename, fsnotify.Remove} {
		w.handleEvent(fsnotify.Event{Name: filepath.Join(authDir, "quota-history.db"), Op: op})
	}
	if got := atomic.LoadInt32(&reloads); got != 0 {
		t.Fatalf("quota history store triggered %d reloads", got)
	}
	if len(w.lastAuthHashes) != 0 {
		t.Fatalf("quota history store was observed as an auth file: %v", w.lastAuthHashes)
	}
}
