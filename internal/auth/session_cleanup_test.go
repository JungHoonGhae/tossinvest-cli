package auth

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/JungHoonGhae/tossinvest-cli/internal/session"
)

const syntheticState = `{"cookies":[{"name":"SESSION","value":"new"}],"origins":[]}`

func writeState(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "state.json")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func assertGone(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("%s must be removed, got %v", filepath.Base(path), err)
	}
}

func TestLoginRemovesHelperStateWhenImportFails(t *testing.T) {
	t.Parallel()
	statePath := writeState(t, `{"cookies":`)
	sessionPath := filepath.Join(t.TempDir(), "session.json")
	svc := NewService(session.NewFileStore(sessionPath), sessionPath, Options{
		Runner: fakeLoginRunner{result: &LoginResult{Status: "ok", StorageStatePath: statePath}},
	})
	if _, err := svc.Login(context.Background()); err == nil {
		t.Fatal("expected the import to fail")
	}
	assertGone(t, statePath)
}

func TestLoginRemovesHelperStateWhenSaveFails(t *testing.T) {
	t.Parallel()
	statePath := writeState(t, syntheticState)
	notADir := writeState(t, "")
	sessionPath := filepath.Join(notADir, "session.json")
	svc := NewService(session.NewFileStore(sessionPath), sessionPath, Options{
		Runner: fakeLoginRunner{result: &LoginResult{Status: "ok", StorageStatePath: statePath, UserAgent: "UA"}},
	})
	if _, err := svc.Login(context.Background()); err == nil {
		t.Fatal("expected the save to fail")
	}
	assertGone(t, statePath)
}

func TestLogoutRemovesLeftoverHelperState(t *testing.T) {
	t.Parallel()
	for _, hasSession := range []bool{true, false} {
		statePath := writeState(t, syntheticState)
		sessionPath := filepath.Join(t.TempDir(), "session.json")
		store := session.NewFileStore(sessionPath)
		if hasSession {
			if err := store.Save(context.Background(), &session.Session{}); err != nil {
				t.Fatal(err)
			}
		}
		svc := NewService(store, sessionPath, Options{LoginConfig: LoginConfig{StorageStatePath: statePath}})
		cleared, err := svc.Logout(context.Background())
		if err != nil || cleared != hasSession {
			t.Fatalf("Logout = %v, %v; want %v", cleared, err, hasSession)
		}
		assertGone(t, statePath)
		assertGone(t, sessionPath)
	}
}

// duringRefresh runs other between refreshAndSave's read and write, giving it
// time to finish there if nothing holds it back, and returns once both ended.
func duringRefresh(t *testing.T, store session.Store, path string, other func(*Service) error) {
	t.Helper()
	done := make(chan error, 1)
	err := NewService(store, path, Options{}).refreshAndSave(context.Background(), func(fresh *session.Session) {
		// A second Service stands in for another tossctl process.
		go func() { done <- other(NewService(session.NewFileStore(path), path, Options{})) }()
		select {
		case err := <-done:
			done <- err
		case <-time.After(150 * time.Millisecond):
		}
		expiry := time.Now()
		fresh.ServerExpiresAt = &expiry
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestLogoutDuringRefreshIsNotUndone(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "session.json")
	store := session.NewFileStore(path)
	if err := store.Save(context.Background(), &session.Session{Cookies: map[string]string{"SESSION": "old"}}); err != nil {
		t.Fatal(err)
	}
	duringRefresh(t, store, path, func(other *Service) error {
		_, err := other.Logout(context.Background())
		return err
	})
	if _, err := store.Load(context.Background()); !errors.Is(err, session.ErrNoSession) {
		t.Fatalf("logout must win over a refresh in progress, got %v", err)
	}
}

func TestLoginDuringRefreshIsNotOverwritten(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "session.json")
	store := session.NewFileStore(path)
	if err := store.Save(context.Background(), &session.Session{Cookies: map[string]string{"SESSION": "old"}}); err != nil {
		t.Fatal(err)
	}
	statePath := writeState(t, syntheticState)
	duringRefresh(t, store, path, func(other *Service) error {
		_, err := other.ImportPlaywrightState(context.Background(), statePath)
		return err
	})
	stored, err := store.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if stored.Cookies["SESSION"] != "new" {
		t.Fatalf("new login cookies must survive, got %q", stored.Cookies["SESSION"])
	}
}
