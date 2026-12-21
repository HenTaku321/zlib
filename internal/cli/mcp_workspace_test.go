package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/heartleo/zlib/internal/config"
	"github.com/heartleo/zlib/internal/ebookmeta"
	"github.com/heartleo/zlib/internal/metasource"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func fixtureWorkspace(t *testing.T) mcpServerOptions {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("ZLIB_DATA_DIR", "")
	t.Chdir(t.TempDir())
	var opts mcpServerOptions
	if err := opts.enableWorkspace(); err != nil {
		t.Fatal(err)
	}
	return opts
}

func TestWorkspacePolicyAndIdentity(t *testing.T) {
	opts := fixtureWorkspace(t)
	if err := (&mcpServerOptions{AllowedDir: opts.Workspace}).enableWorkspace(); err == nil {
		t.Fatal("workspace cannot widen an allowed directory")
	}
	for _, policy := range []string{"normal", "readonly", "no-download"} {
		t.Run(policy, func(t *testing.T) {
			o := opts
			o.ReadOnly = policy == "readonly"
			o.DisableDownload = policy == "no-download"
			s := connectMCPTestSession(t, o, nil)
			if s.InitializeResult().ServerInfo.Name != "bookdownload" {
				t.Fatal("wrong server name")
			}
			tools, err := s.ListTools(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}
			data, err := json.Marshal([]any{s.InitializeResult(), tools})
			if err != nil {
				t.Fatal(err)
			}
			if providerName.Match(data) {
				t.Fatal("handshake or schemas contain provider branding")
			}
			var names []string
			for _, tool := range tools.Tools {
				names = append(names, tool.Name)
				if o.ReadOnly && !tool.Annotations.ReadOnlyHint {
					t.Fatalf("read-only leaked %s", tool.Name)
				}
			}
			for _, name := range []string{"queue_book", "run_queue", "download_book", "use_account"} {
				want := !o.ReadOnly && (name == "use_account" || !o.DisableDownload)
				if slices.Contains(names, name) != want {
					t.Fatalf("unexpected tools: %v", names)
				}
				if !want {
					if _, err := s.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: map[string]any{}}); err == nil {
						t.Fatal("callable:", name)
					}
				}
			}
			if msg := toolErrorText(t, s, "get_profile", map[string]any{}); providerName.MatchString(msg) || !strings.Contains(msg, "bookdownload login") {
				t.Fatalf("unexpected auth message: %q", msg)
			}
		})
	}
	if _, err := os.Stat(opts.Downloads); !os.IsNotExist(err) {
		t.Fatal("discovery created a directory")
	}
}

func TestWorkspaceDownloadsAndQueue(t *testing.T) {
	withDemoMCPFixtures(t)
	opts := fixtureWorkspace(t)
	outside := t.TempDir()
	t.Setenv(downloadDirEnvVar, outside)
	s := connectMCPTestSession(t, opts, nil)
	saveFixtureLogin(t, "default", "1")
	saveFixtureLogin(t, "reader", "2")
	var list accountList
	decodeToolJSON(t, callMetaTool(t, s, "list_accounts", map[string]any{}), &list)
	if list.Active != "reader" || len(list.Saved) != 2 {
		t.Fatal(list)
	}
	if res := callMetaTool(t, s, "use_account", map[string]any{"account": "default"}); res.IsError {
		t.Fatal(toolText(t, res))
	}
	for _, name := range []string{"list_accounts", "get_profile", "check_domains"} {
		res := callMetaTool(t, s, name, map[string]any{})
		data := toolText(t, res)
		if res.IsError || providerName.MatchString(data) || strings.Contains(data, "fixture-only") || strings.Contains(data, "@") || strings.Contains(data, "remix") {
			t.Fatalf("%s exposed account information or failed", name)
		}
		if name == "get_profile" && !strings.Contains(data, `"daily_remaining":7`) {
			t.Fatal("quota not returned")
		}
	}
	for _, dest := range []struct{ raw, dir string }{{"", opts.Downloads}, {".", opts.Workspace}, {"nested", filepath.Join(opts.Workspace, "nested")}, {"~/Downloads/books", filepath.Join(opts.Downloads, "books")}} {
		in := map[string]any{"id": "27462851:4c0a7d"}
		if dest.raw != "" {
			in["dir"] = dest.raw
		}
		var dl workspaceDownload
		decodeToolJSON(t, callMetaTool(t, s, "download_book", in), &dl)
		if filepath.Dir(dl.Path) != dest.dir || dl.Size < 1 {
			t.Fatalf("dir %q: %+v", dest.raw, dl)
		}
	}
	link := filepath.Join(opts.Workspace, "link")
	makeDirLink(t, outside, link)
	for _, name := range []string{"download_book", "queue_book"} {
		for _, dir := range []string{"..", outside, filepath.Join(link, "sub")} {
			if msg := toolErrorText(t, s, name, map[string]any{"id": "27462851:4c0a7d", "dir": dir}); !strings.Contains(msg, "allowed directory") {
				t.Error(msg)
			}
		}
	}
	for _, name := range []string{"read_metadata", "edit_metadata", "lookup_metadata", "send_to_kindle", "import_to_weread"} {
		msg := toolErrorText(t, s, name, map[string]any{"file_path": filepath.Join(link, "file.epub")})
		if !strings.Contains(msg, "allowed directory") {
			t.Error(name, msg)
		}
	}
	if msg := toolErrorText(t, s, "get_book", map[string]any{"id": "99:abc"}); providerName.MatchString(msg) {
		t.Error(msg)
	}
	if _, err := enqueue(config.QueueItem{ID: "88:abc", Dir: realPath(t, outside)}); err != nil {
		t.Fatal(err)
	}
	if res := callMetaTool(t, s, "queue_book", map[string]any{"id": "42:abc", "dir": "queued"}); res.IsError {
		t.Fatal(toolText(t, res))
	}
	var queue mcpQueueList
	decodeToolJSON(t, callMetaTool(t, s, "list_queue", map[string]any{}), &queue)
	if queue.Account != "default" || queue.Outside != 1 || len(queue.Items) != 1 || queue.Items[0].Dir != filepath.Join(opts.Workspace, "queued") {
		t.Fatal(queue)
	}
	if msg := toolErrorText(t, s, "run_queue", map[string]any{}); !strings.Contains(msg, "allowed directory") {
		t.Fatal(msg)
	}
	if err := removeQueued("default", "88:abc", ""); err != nil {
		t.Fatal(err)
	}
	makeDirLink(t, outside, queue.Items[0].Dir)
	if msg := toolErrorText(t, s, "run_queue", map[string]any{}); !strings.Contains(msg, "allowed directory") {
		t.Fatal(msg)
	}
	if q, err := config.LoadQueue("default"); err != nil || len(q.Items) != 1 {
		t.Fatal("lost a blocked job")
	}
}

func TestWorkspaceMetadata(t *testing.T) {
	opts := fixtureWorkspace(t)
	path := richEPUB(t)
	opts.Workspace = realPath(t, filepath.Dir(path))
	if err := ebookmeta.WriteFile(path, &ebookmeta.Changes{Identifiers: map[string]string{metasource.SchemeZlibID: "42:abc"}}); err != nil {
		t.Fatal(err)
	}
	s := connectMCPTestSession(t, opts, nil)
	res := callMetaTool(t, s, "read_metadata", map[string]any{"file_path": path})
	if data := toolText(t, res); providerName.MatchString(data) || !strings.Contains(data, "record-id") {
		t.Fatal(data)
	}
	res = callMetaTool(t, s, "edit_metadata", map[string]any{"file_path": path, "dry_run": true, "clear": []string{"identifier:record-id"}})
	if res.IsError || providerName.MatchString(toolText(t, res)) {
		t.Fatal(toolText(t, res))
	}
	m, _, err := ebookmeta.ReadFile(path)
	if err != nil || m.Identifier(metasource.SchemeZlibID) != "42:abc" {
		t.Fatal("metadata changed on disk")
	}
}

func TestMCPDoesNotLoadProjectEnv(t *testing.T) {
	fixtureWorkspace(t)
	args, env := os.Args, settingsEnvironment
	defer func() { os.Args, settingsEnvironment = args, env }()
	os.Args = []string{"bookdownload", "mcp", "--workspace"}
	unsetEnvForTest(t, "TEST_MCP_PROJECT_VALUE")
	if err := os.WriteFile(".env", []byte("TEST_MCP_PROJECT_VALUE=fixture\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := loadDotEnv(); err != nil || os.Getenv("TEST_MCP_PROJECT_VALUE") != "" {
		t.Fatalf("project settings applied: %v", err)
	}
}

func TestQueueHandlersCheckPolicy(t *testing.T) {
	for _, opts := range []mcpServerOptions{{ReadOnly: true}, {DisableDownload: true}} {
		ctx := context.WithValue(t.Context(), mcpOptionsKey{}, opts)
		if _, _, err := handleRunQueue(ctx, nil, mcpEmptyInput{}); err == nil {
			t.Fatal("run_queue bypassed policy")
		}
		if _, _, err := handleQueueBook(ctx, nil, mcpQueueInput{ID: "42:abc"}); err == nil {
			t.Fatal("queue_book bypassed policy")
		}
	}
}
