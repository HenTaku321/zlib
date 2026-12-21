package config

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestIndependentLoginsAndLegacySession(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("ZLIB_DATA_DIR", dir)
	if err := SaveSession(Session{Cookies: map[string]string{"a": "fixture"}, Domain: "default.example.test"}); err != nil {
		t.Fatal(err)
	}
	if name, s, err := LoadActiveSession(); err != nil || name != DefaultAccount || s.Domain != "default.example.test" {
		t.Fatal("existing login was not selected")
	}
	if err := SaveLogin("reader", Session{Cookies: map[string]string{"a": "fixture"}, Domain: "reader.example.test"}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"../test", "", "a/b", "a\\b", ".hidden", "abc.json", "Upper", strings.Repeat("x", 33)} {
		if err := SaveLogin(name, Session{}); err == nil {
			t.Errorf("invalid alias accepted: %q", name)
		}
		if _, err := RemoveAccount(name); err == nil {
			t.Errorf("invalid removal accepted: %q", name)
		}
	}
	if err := UseAccount("missing"); err == nil {
		t.Fatal("switched without a login")
	}
	if name, s, err := LoadActiveSession(); err != nil || name != "reader" || s.Domain != "reader.example.test" {
		t.Fatal("unsuccessful switch changed the login")
	}
	if s, err := LoadSession(); err != nil || s.Domain != "default.example.test" {
		t.Fatal("default login was overwritten")
	}
	names, err := ListAccounts()
	if err != nil || len(names) != 2 || !slices.Contains(names, "reader") || !slices.Contains(names, DefaultAccount) {
		t.Fatalf("unexpected aliases: %v %v", names, err)
	}
	for _, file := range []string{"session-reader.json", "active-account"} {
		info, err := os.Stat(filepath.Join(dir, file))
		if err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
			t.Fatalf("not private: %s", file)
		}
	}
	if ok, err := RemoveAccount("reader"); !ok || err != nil {
		t.Fatal(err)
	}
	if name, _, err := LoadActiveSession(); name != "reader" || !errors.Is(err, os.ErrNotExist) {
		t.Fatal("logout fell back to another login")
	}
	if err := UseAccount(DefaultAccount); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "active-account"), []byte("../other"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LoadActiveSession(); err == nil {
		t.Fatal("invalid selector accepted")
	}
}

func TestQueueTransactions(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("ZLIB_DATA_DIR", dir)
	for _, id := range []string{"", "42", "42:foo:bar", "https://example.test", "1:abc?token=fixture", "../x:y"} {
		if (QueueItem{ID: id, Dir: dir}).Validate() == nil {
			t.Errorf("invalid ID accepted: %q", id)
		}
	}
	item := QueueItem{ID: "42:abc", Dir: dir}
	if err := UpdateQueue("test", func(q *Queue) error {
		if err := UpdateQueue("test", func(*Queue) error { return nil }); err == nil || !strings.Contains(err.Error(), "busy") {
			t.Fatalf("concurrent writer accepted: %v", err)
		}
		q.Owner = "test"
		q.Items = []QueueItem{item}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	path, err := queueFile("test")
	if err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(path); err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
		t.Fatal("queue file is not private")
	}
	stop := errors.New("cancel")
	if err := UpdateQueue("test", func(q *Queue) error { q.Items = nil; return stop }); !errors.Is(err, stop) {
		t.Fatal(err)
	}
	if q, err := LoadQueue("test"); err != nil || !slices.Equal(q.Items, []QueueItem{item}) {
		t.Fatal("failed update lost the queue")
	}
	if err := os.WriteFile(path, []byte("{broken"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := UpdateQueue("test", func(*Queue) error { return nil }); err == nil {
		t.Fatal("accepted a corrupt queue")
	}
}
