package files

import (
	"context"
	"errors"
	"io"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	. "github.com/mickael-kerjean/filestash/server/pkg/config"
	. "github.com/mickael-kerjean/filestash/server/pkg/core"
	. "github.com/mickael-kerjean/filestash/server/pkg/kernel"
	. "github.com/mickael-kerjean/filestash/server/pkg/utils"
)

type fakeFileInfo struct {
	name  string
	isDir bool
}

func (f fakeFileInfo) Name() string       { return f.name }
func (f fakeFileInfo) Size() int64        { return 0 }
func (f fakeFileInfo) Mode() os.FileMode  { return 0 }
func (f fakeFileInfo) ModTime() time.Time { return time.Time{} }
func (f fakeFileInfo) IsDir() bool        { return f.isDir }
func (f fakeFileInfo) Sys() any           { return nil }

type fakeSearchFile struct {
	fakeFileInfo
	path string
}

func (f fakeSearchFile) Path() string { return f.path }

type fakeBackend struct {
	lsError error
	closed  chan struct{}
	once    sync.Once
}

func (b *fakeBackend) Init(map[string]string, *App) (IBackend, error) { return b, nil }
func (b *fakeBackend) Ls(string) ([]os.FileInfo, error)               { return nil, b.lsError }
func (b *fakeBackend) Stat(string) (os.FileInfo, error)               { return nil, ErrNotFound }
func (b *fakeBackend) Cat(string) (io.ReadCloser, error)              { return nil, ErrNotImplemented }
func (b *fakeBackend) Mkdir(string) error                             { return ErrNotImplemented }
func (b *fakeBackend) Rm(string) error                                { return ErrNotImplemented }
func (b *fakeBackend) Mv(string, string) error                        { return ErrNotImplemented }
func (b *fakeBackend) Save(string, io.Reader) error                   { return ErrNotImplemented }
func (b *fakeBackend) Touch(string) error                             { return ErrNotImplemented }
func (b *fakeBackend) LoginForm() Form {
	return Form{Elmnts: []FormElement{{Name: "secret_access_key"}}}
}
func (b *fakeBackend) Close() error {
	if b.closed == nil {
		return nil
	}
	b.once.Do(func() { close(b.closed) })
	return nil
}

type recordingSearchEngine struct {
	mu        sync.Mutex
	backends  []IBackend
	paths     []string
	active    int
	maxActive int
	release   chan struct{}
}

func (e *recordingSearchEngine) Query(app App, path string, term string) ([]IFile, error) {
	e.mu.Lock()
	e.backends = append(e.backends, app.Backend)
	e.paths = append(e.paths, path)
	e.active++
	if e.active > e.maxActive {
		e.maxActive = e.active
	}
	e.mu.Unlock()
	defer func() {
		e.mu.Lock()
		e.active--
		e.mu.Unlock()
	}()

	if e.release != nil {
		select {
		case <-e.release:
		case <-app.Context.Done():
			return nil, app.Context.Err()
		}
	}

	switch app.Session["label"] {
	case "broken":
		return nil, errors.New("storage unavailable")
	case "first":
		return []IFile{
			File{FName: "report.txt", FType: "file", FPath: "/a/report.txt"},
			File{FName: "only-first.txt", FType: "file", FPath: "/only-first.txt"},
		}, nil
	case "second":
		return []IFile{
			File{FName: "report.txt", FType: "file", FPath: "/a/report.txt"},
			File{FName: "only-first.txt", FType: "file", FPath: "/only-first.txt"},
			fakeSearchFile{fakeFileInfo: fakeFileInfo{name: "report.txt"}, path: "/b/report.txt"},
		}, nil
	default:
		return []IFile{}, nil
	}
}

type panicSearchEngine struct{}

func (panicSearchEngine) Query(App, string, string) ([]IFile, error) {
	panic("storage panic")
}

func TestSearchAllGroupsResultsAndKeepsOneStorageFailureSeparate(t *testing.T) {
	targets := []SearchStorageTarget{
		NewSearchStorageTarget("first", map[string]string{"type": "test", "label": "first"}, &fakeBackend{closed: make(chan struct{})}),
		NewSearchStorageTarget("second", map[string]string{"type": "test", "label": "second"}, &fakeBackend{closed: make(chan struct{})}),
		NewSearchStorageTarget("broken", map[string]string{"type": "test", "label": "broken"}, &fakeBackend{closed: make(chan struct{})}),
	}
	engine := &recordingSearchEngine{}

	results := SearchAll(App{Context: context.Background(), Session: map[string]string{}}, targets, "/", "report", engine)
	engine.mu.Lock()
	paths := append([]string(nil), engine.paths...)
	engine.mu.Unlock()
	if len(paths) != 3 {
		t.Fatalf("expected each storage to be queried once, got %v", paths)
	}
	for _, queryPath := range paths {
		if queryPath != "/" {
			t.Fatalf("expected aggregate base path to be used, got %q", queryPath)
		}
	}

	if len(results.Groups) != 3 {
		t.Fatalf("expected 3 groups, got %d", len(results.Groups))
	}
	if len(results.Errors) != 1 || results.Errors[0].Storage != "broken" || results.Errors[0].Message != "storage unavailable" {
		t.Fatalf("expected only broken storage error, got %#v", results.Errors)
	}
	if len(results.Files) != 3 {
		t.Fatalf("expected report.txt to be deduplicated, got %#v", results.Files)
	}
	var onlyFirst *AggregatedSearchFile
	for i := range results.Files {
		if results.Files[i].Name() == "only-first.txt" {
			onlyFirst = &results.Files[i]
			break
		}
	}
	if onlyFirst == nil {
		t.Fatal("only-first.txt missing from deduplicated files")
	}
	if onlyFirst.Storage != "first, second" || len(onlyFirst.Locations) != 2 {
		t.Fatalf("expected identical file to be merged with locations, got %#v", onlyFirst)
	}

	var report *AggregatedSearchFile
	for i := range results.Files {
		if results.Files[i].Name() == "report.txt" {
			report = &results.Files[i]
			break
		}
	}
	if report == nil {
		t.Fatal("report.txt missing from deduplicated files")
	}
	if report.Storage != "first, second" {
		t.Fatalf("expected both storages to be marked on report.txt, got %q", report.Storage)
	}
	if len(report.Locations) != 2 {
		t.Fatalf("expected identical report paths to retain two locations, got %#v", report.Locations)
	}
	for _, target := range targets {
		select {
		case <-target.backend.(*fakeBackend).closed:
		case <-time.After(time.Second):
			t.Fatalf("backend %s was not closed", target.Name)
		}
	}
}

func TestSearchAllRunsStorageSearchesConcurrently(t *testing.T) {
	release := make(chan struct{})
	engine := &recordingSearchEngine{release: release}
	targets := make([]SearchStorageTarget, 4)
	for i := range targets {
		targets[i] = NewSearchStorageTarget("storage", map[string]string{"type": "test", "label": "storage"}, &fakeBackend{closed: make(chan struct{})})
	}

	done := make(chan AggregatedSearchResults, 1)
	go func() {
		done <- SearchAll(App{Context: context.Background(), Session: map[string]string{}}, targets, "/", "q", engine)
	}()

	deadline := time.After(time.Second)
	for {
		engine.mu.Lock()
		maxActive := engine.maxActive
		engine.mu.Unlock()
		if maxActive == len(targets) {
			break
		}
		select {
		case <-deadline:
			close(release)
			t.Fatalf("expected all %d searches to run concurrently, max was %d", len(targets), maxActive)
		default:
			time.Sleep(5 * time.Millisecond)
		}
	}
	close(release)

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("aggregate search did not finish")
	}
}

func TestSearchAllReturnsGroupErrorsWhenRequestIsCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	release := make(chan struct{})
	defer close(release)
	targets := []SearchStorageTarget{
		NewSearchStorageTarget("unavailable", map[string]string{"type": "test", "label": "unavailable"}, &fakeBackend{closed: make(chan struct{})}),
		NewSearchStorageTarget("blocked", map[string]string{"type": "test", "label": "blocked"}, &fakeBackend{closed: make(chan struct{})}),
	}

	results := SearchAll(App{Context: ctx, Session: map[string]string{}}, targets, "/", "q", &recordingSearchEngine{release: release})

	if len(results.Groups) != 2 || results.Groups[0].Error == "" || results.Groups[1].Error == "" {
		t.Fatalf("expected cancelled group to contain an error, got %#v", results.Groups)
	}
	if len(results.Errors) != 2 {
		t.Fatalf("expected storage-specific cancellation errors, got %#v", results.Errors)
	}
	if len(results.Files) != 0 {
		t.Fatalf("expected no files from cancelled search, got %#v", results.Files)
	}
}

func TestSearchAllWithoutTargetsReturnsEmptyCollections(t *testing.T) {
	results := SearchAll(App{Context: context.Background()}, nil, "/", "q", &recordingSearchEngine{})

	if len(results.Files) != 0 || len(results.Groups) != 0 || len(results.Errors) != 0 {
		t.Fatalf("expected empty collections, got %#v", results)
	}
}

func TestSearchAllConvertsOneStoragePanicIntoGroupError(t *testing.T) {
	targets := []SearchStorageTarget{
		NewSearchStorageTarget("panic", map[string]string{"type": "test", "label": "panic"}, &fakeBackend{closed: make(chan struct{})}),
	}

	results := SearchAll(App{Context: context.Background(), Session: map[string]string{}}, targets, "/", "q", panicSearchEngine{})

	if len(results.Groups) != 1 || results.Groups[0].Error != "storage panic" {
		t.Fatalf("expected panic to become a storage group error, got %#v", results.Groups)
	}
	if len(results.Errors) != 1 || results.Files != nil && len(results.Files) != 0 {
		t.Fatalf("expected one error and no files, got %#v", results)
	}
}

func TestFileSearchAllReturnsStorageGroupsAndPartialErrors(t *testing.T) {
	t.Setenv("FILESTASH_PATH", t.TempDir())
	if err := Config.Load(); err != nil {
		t.Fatalf("load config: %v", err)
	}
	Config.Get("general.secret_key").Set("1234567890abcdef")

	Backend.Register("aggregate-test", &fakeBackend{})
	originalEngine := Hooks.Get.SearchEngine()
	Hooks.Register.SearchEngine(&recordingSearchEngine{})
	t.Cleanup(func() { Hooks.Register.SearchEngine(originalEngine) })

	configBytes := []byte(`{"connections":[{"type":"aggregate-test","label":"first"},{"type":"aggregate-test","label":"broken"}]}`)
	if err := SaveConfig(configBytes); err != nil {
		t.Fatalf("save config: %v", err)
	}
	if err := Config.Load(); err != nil {
		t.Fatalf("reload config: %v", err)
	}

	req := httptest.NewRequest("GET", "/api/files/search/all?path=/&q=report", nil)
	res := httptest.NewRecorder()
	FileSearchAll(&App{
		Context: context.Background(),
		Session: map[string]string{},
	}, res, req)

	if res.Code != 200 {
		t.Fatalf("expected partial success status 200, got %d: %s", res.Code, res.Body.String())
	}
	body := res.Body.String()
	if !strings.Contains(body, `"storage": "first"`) || !strings.Contains(body, `"storage": "broken"`) {
		t.Fatalf("expected grouped storage results, got %s", body)
	}
	if !strings.Contains(body, `"message": "storage unavailable"`) {
		t.Fatalf("expected broken storage error to remain visible, got %s", body)
	}

	req = httptest.NewRequest("GET", "/api/files/search/all?path=relative&q=report", nil)
	res = httptest.NewRecorder()
	FileSearchAll(&App{
		Context: context.Background(),
		Session: map[string]string{},
	}, res, req)
	if res.Code != 503 {
		t.Fatalf("expected relative path to be rejected, got status %d: %s", res.Code, res.Body.String())
	}

	req = httptest.NewRequest("GET", "/api/files/search/all?path=/safe/&q=report", nil)
	res = httptest.NewRecorder()
	FileSearchAll(&App{
		Context: context.Background(),
		Session: map[string]string{},
	}, res, req)
	if res.Code != 200 {
		t.Fatalf("expected directory search path to keep trailing slash, got status %d: %s", res.Code, res.Body.String())
	}
	engine := Hooks.Get.SearchEngine().(*recordingSearchEngine)
	engine.mu.Lock()
	defer engine.mu.Unlock()
	for _, queryPath := range engine.paths[len(engine.paths)-2:] {
		if queryPath != "/safe/" {
			t.Fatalf("expected directory path to be preserved, got %q", queryPath)
		}
	}
}

func TestSearchTargetsFromConnectionsKeepsConnectionFieldsAndAddsSessionDefaults(t *testing.T) {
	Backend.Register("aggregate-s3", &fakeBackend{})
	targets := searchTargetsFromConnections(
		[]map[string]any{
			{"type": "aggregate-s3", "label": "docs", "endpoint": "https://example"},
			{"label": "missing-type"},
		},
		map[string]string{"secret_access_key": "session-secret", "password": "other-secret", "endpoint": "https://session.example"},
	)

	if len(targets) != 1 {
		t.Fatalf("expected only valid connection to become a target, got %#v", targets)
	}
	if targets[0].Name != "docs" || targets[0].Params["type"] != "aggregate-s3" ||
		targets[0].Params["endpoint"] != "https://example" ||
		targets[0].Params["secret_access_key"] != "session-secret" ||
		targets[0].Params["password"] != "" {
		t.Fatalf("connection parameters were not preserved correctly: %#v", targets[0])
	}
}
