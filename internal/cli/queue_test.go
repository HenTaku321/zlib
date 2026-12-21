package cli

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"github.com/heartleo/zlib/internal/config"
	"github.com/heartleo/zlib/internal/zlib"
)

func saveFixtureLogin(t *testing.T, alias, id string) {
	t.Helper()
	if err := config.SaveLogin(alias, config.Session{Cookies: map[string]string{"remix_userid": id, "remix_userkey": "fixture-only"}, Domain: zlib.DefaultEAPIDomain}); err != nil {
		t.Fatal(err)
	}
}

func TestShellAccountSwitch(t *testing.T) {
	isolateShellSession(t)
	withLoginDomain(t)
	saveFixtureLogin(t, "default", "1")
	saveFixtureLogin(t, "reader", "2")
	m := newShellModel()
	m.dispatch("/accounts")
	if view := ansi.Strip(m.View().Content); !strings.Contains(view, "Active: reader") || strings.Contains(view, "fixture-only") {
		t.Fatal(view)
	} else {
		t.Log(view)
	}
	m.previous = feedTestModel()
	m.pending = "/favorites"
	m.dispatch("/account default")
	if m.previous != nil || m.pending != "" || m.page != nil || !m.signedIn || m.status != "Active: default" {
		t.Fatal("kept stale account state")
	}
	m.dispatch("/queue")
	if view := ansi.Strip(m.View().Content); !strings.Contains(view, "default: 0 pending") {
		t.Fatal(view)
	} else {
		t.Log(view)
	}
	if err := rememberLoginEmail("reader@example.test"); err != nil {
		t.Fatal(err)
	}
	m.dispatch("/login second")
	if m.loginAccount != "second" || m.page.(inlineForm).fields[0].value != "" {
		t.Fatal("prefilled another account's email")
	}
	t.Log(ansi.Strip(m.View().Content))
	t.Setenv(zlib.EnvDomain, "https://example.test")
	if domain, err := resolveAccountLoginDomain("reader", ""); err != nil || domain != zlib.DefaultEAPIDomain {
		t.Fatal("re-login inherited another account's origin")
	}
	if err := config.UseAccount("reader"); err != nil {
		t.Fatal(err)
	}
	c, err := loadSessionClient()
	if err != nil || c.Domain() != zlib.DefaultEAPIDomain {
		t.Fatal("named login inherited global domain")
	}
	if _, err := clearSavedSession(); err != nil {
		t.Fatal(err)
	}
	if _, err := loadSessionClient(); !errors.Is(err, errNotLoggedIn) {
		t.Fatal("expected signed out")
	}
}

func TestQueueQuotaAndResume(t *testing.T) {
	t.Setenv("ZLIB_DATA_DIR", t.TempDir())
	t.Setenv(zlib.EnvProxy, "")
	saveFixtureLogin(t, "default", "1")
	saveFixtureLogin(t, "reader", "2")
	item := config.QueueItem{ID: "42:abc", Dir: realPath(t, t.TempDir())}
	for range 2 {
		if _, err := enqueue(item); err != nil {
			t.Fatal(err)
		}
	}
	if q, err := config.LoadQueue("reader"); err != nil || len(q.Items) != 1 {
		t.Fatal("duplicate queue request")
	}
	var profiles, files, remaining atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/eapi/user/profile":
			profiles.Add(1)
			if r.Header.Get("remix-userid") != "2" {
				t.Error("used another account")
			}
			if remaining.Load() < 0 {
				fmt.Fprint(w, `{"success":1,"user":{"id":2}}`)
				return
			}
			fmt.Fprintf(w, `{"success":1,"user":{"id":2,"downloads_today":0,"downloads_limit":%d}}`, remaining.Load())
		case "/eapi/book/42/abc":
			fmt.Fprint(w, `{"success":1,"book":{"id":42,"hash":"abc","title":"Fixture"}}`)
		case "/eapi/book/42/abc/file":
			fmt.Fprintf(w, `{"success":1,"file":{"downloadLink":"http://%s/file"}}`, r.Host)
		case "/file":
			files.Add(1)
			w.Header().Set("Content-Disposition", "attachment; filename=fixture.txt")
			fmt.Fprint(w, "local fixture")
		default:
			fmt.Fprint(w, `{"success":0,"error":"unknown book"}`)
		}
	}))
	defer server.Close()
	runner := queueRunner{client: func(name string, s config.Session) (*zlib.Client, error) {
		if name != "reader" {
			t.Fatal("followed another alias")
		}
		c := zlib.NewClient(zlib.WithDomain(server.URL))
		c.SetCookies(s.Cookies)
		return c, nil
	}, checkDir: resolveQueueDir}
	ctx := t.Context()
	out, err := runner.run(ctx)
	if err != nil || !out.Paused || profiles.Load() != 1 || files.Load() != 0 {
		t.Fatalf("expected pause: %+v %v", out, err)
	}
	if err := config.UseAccount("default"); err != nil {
		t.Fatal(err)
	}
	if out, err = runner.run(ctx); err != nil || len(out.Saved) != 0 || profiles.Load() != 1 {
		t.Fatal("empty queue made a request")
	}
	if err := config.UseAccount("reader"); err != nil {
		t.Fatal(err)
	}
	runner.wait = func(context.Context) error { return config.UseAccount("default") }
	if _, err = runner.run(ctx); err == nil || !strings.Contains(err.Error(), "changed") {
		t.Fatal("runner followed account switch")
	}
	saveFixtureLogin(t, "reader", "3")
	if _, err = runner.run(ctx); !errors.Is(err, errQueueOwner) {
		t.Fatal("reused alias changed task owner")
	}
	saveFixtureLogin(t, "reader", "2")
	runner.wait = func(context.Context) error { remaining.Store(1); return nil }
	if out, err = runner.run(ctx); err != nil || len(out.Saved) != 1 || out.Paused || files.Load() != 1 {
		t.Fatalf("resume failed: %+v %v", out, err)
	}
	if data, err := os.ReadFile(out.Saved[0]); err != nil || string(data) != "local fixture" {
		t.Fatal("missing file")
	}
	if q, err := config.LoadQueue("reader"); err != nil || len(q.Items) != 0 {
		t.Fatal("saved item still queued")
	}
	remaining.Store(-1)
	runner.wait = nil
	if _, err := enqueue(item); err != nil {
		t.Fatal(err)
	}
	bad := config.QueueItem{ID: "99:bad", Dir: filepath.Join(item.Dir, "missing")}
	if _, err := enqueue(bad); err != nil {
		t.Fatal(err)
	}
	if out, err = runner.run(ctx); err == nil || out.Paused || len(out.Saved) != 1 || files.Load() != 2 {
		t.Fatalf("unknown quota or partial error: %v %+v", err, out)
	}
	if q, err := config.LoadQueue("reader"); err != nil || len(q.Items) != 1 || q.Items[0] != bad {
		t.Fatal("failure did not preserve pending job")
	}
	if err := removeQueued("reader", bad.ID, ""); err != nil {
		t.Fatal(err)
	}
}
