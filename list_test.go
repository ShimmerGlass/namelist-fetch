package main

import (
	"bufio"
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTransform(t *testing.T) {
	in := strings.Join([]string{
		"# comment",
		"",
		"127.0.0.1 localhost",
		"0.0.0.0 0.0.0.0",
		"0.0.0.0 Ads.example.com # inline comment",
		"0.0.0.0 a.example.com b.example.com",
		"domain-only.example.com",
		"1.2.3.4",
	}, "\n")

	tests := []struct {
		format string
		want   string
	}{
		{formatNameOnly, "ads.example.com\na.example.com\nb.example.com\ndomain-only.example.com\n"},
		{formatAddressAndName, "0.0.0.0 ads.example.com\n0.0.0.0 a.example.com\n0.0.0.0 b.example.com\n0.0.0.0 domain-only.example.com\n"},
	}

	for _, tt := range tests {
		t.Run(tt.format, func(t *testing.T) {
			cfgFormat = tt.format
			out := &bytes.Buffer{}
			if err := transform(strings.NewReader(in), out); err != nil {
				t.Fatal(err)
			}
			if out.String() != tt.want {
				t.Errorf("got %q, want %q", out.String(), tt.want)
			}
		})
	}
}

func TestTransformAdblock(t *testing.T) {
	cfgFormat = formatNameOnly
	in := strings.Join([]string{
		"[Adblock Plus]",
		"! Title: Some list",
		"! pro",
		"||Ads.example.com^",
		"||track_1.example-2.com^ # inline comment",
		"  ||spaces.example.com^\r",
		"@@||allowed.example.com^",
		"||options.example.com^$third-party",
		"||ads*.example.com^",
		"||path.example.com/ads^",
		"||no-end.example.com",
		"|https://start.example.com^",
		"||^",
		"||1.2.3.4^",
		"0.0.0.0 hosts.example.com",
	}, "\n")

	out := &bytes.Buffer{}
	if err := transform(strings.NewReader(in), out); err != nil {
		t.Fatal(err)
	}
	want := "ads.example.com\ntrack_1.example-2.com\nspaces.example.com\nhosts.example.com\n"
	if out.String() != want {
		t.Errorf("got %q, want %q", out.String(), want)
	}
}

type failingReader struct{ r *strings.Reader }

func (f failingReader) Read(p []byte) (int, error) {
	n, err := f.r.Read(p)
	if err != nil {
		return n, errors.New("connection reset")
	}
	return n, nil
}

func TestTransformReadError(t *testing.T) {
	cfgFormat = formatNameOnly
	err := transform(failingReader{strings.NewReader("a.com\n")}, &bytes.Buffer{})
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestMergeListDedup(t *testing.T) {
	cfgTempDir = t.TempDir()
	list := listConfig{Name: "L"}
	content := "0.0.0.0 a.com\n127.0.0.1 a.com\n0.0.0.0 b.com\n"
	if err := os.WriteFile(filepath.Join(cfgTempDir, "L"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	out := &bytes.Buffer{}
	w := bufio.NewWriter(out)
	err := mergeList(list, w, map[string]struct{}{})
	if err != nil {
		t.Fatal(err)
	}
	_ = w.Flush()

	if want := "0.0.0.0 a.com\n0.0.0.0 b.com\n"; out.String() != want {
		t.Errorf("got %q, want %q", out.String(), want)
	}
}

func TestListSize(t *testing.T) {
	cfgTempDir = t.TempDir()

	tests := []struct {
		name    string
		content string
		want    int
	}{
		{"empty", "", 0},
		{"lines", "a.com\nb.com\n", 2},
		{"no last newline", "a.com\nb.com", 2},
		{"blank and duplicate lines", "a.com\n\na.com\n", 3},
		{"larger than the buffer", strings.Repeat("a.com\n", 20000), 20000},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := os.WriteFile(filepath.Join(cfgTempDir, "L"), []byte(tt.content), 0o644); err != nil {
				t.Fatal(err)
			}
			got, err := listSize(listConfig{Name: "L"})
			if err != nil || got != tt.want {
				t.Errorf("got %d, %v, want %d", got, err, tt.want)
			}
		})
	}

	if got, err := listSize(listConfig{Name: "missing"}); err != nil || got != 0 {
		t.Errorf("missing: got %d, %v", got, err)
	}
}

func TestLoadListETag(t *testing.T) {
	cfgTempDir = t.TempDir()
	cfgFormat = formatNameOnly

	body := "0.0.0.0 a.com\n"
	var gotINM []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		inm := r.Header.Get("If-None-Match")
		gotINM = append(gotINM, inm)
		if inm == `"v1"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"v1"`)
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()

	list := listConfig{Name: "L", URL: srv.URL}
	path := filepath.Join(cfgTempDir, "L")

	read := func() string {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}

	// initial fetch
	if err := loadList(list); err != nil {
		t.Fatal(err)
	}
	if got := read(); got != "a.com\n" {
		t.Fatalf("got %q", got)
	}

	// not modified
	if err := loadList(list); err != nil {
		t.Fatal(err)
	}
	if got := read(); got != "a.com\n" {
		t.Fatalf("got %q", got)
	}

	// format change must refetch
	cfgFormat = formatAddressAndName
	if err := loadList(list); err != nil {
		t.Fatal(err)
	}
	if got := read(); got != "0.0.0.0 a.com\n" {
		t.Fatalf("got %q", got)
	}

	// missing cached list must refetch
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := loadList(list); err != nil {
		t.Fatal(err)
	}
	if got := read(); got != "0.0.0.0 a.com\n" {
		t.Fatalf("got %q", got)
	}

	want := []string{"", `"v1"`, "", ""}
	if strings.Join(gotINM, ",") != strings.Join(want, ",") {
		t.Errorf("If-None-Match = %q, want %q", gotINM, want)
	}
}

// a list cached by a version that read lists differently is downloaded again
func TestLoadListOldParser(t *testing.T) {
	cfgTempDir = t.TempDir()
	cfgFormat = formatNameOnly

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("If-None-Match") != "" {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		_, _ = w.Write([]byte("||a.com^\n"))
	}))
	defer srv.Close()

	path := filepath.Join(cfgTempDir, "L")
	for name, content := range map[string]string{path: "||a.com^\n", path + ".etag": formatNameOnly + "\n\"v1\""} {
		if err := os.WriteFile(name, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	if err := loadList(listConfig{Name: "L", URL: srv.URL}); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != "a.com\n" {
		t.Errorf("got %q, %v", b, err)
	}
}

func TestListChanged(t *testing.T) {
	cfgTempDir = t.TempDir()
	cfgFormat = formatNameOnly

	body := "# build 1\na.com\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(body)) // no ETag: downloaded every time
	}))
	defer srv.Close()

	list := listConfig{Name: "L", URL: srv.URL}
	if _, ok := listChanged(list); ok {
		t.Error("never downloaded: want no date")
	}

	if err := loadList(list); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-48 * time.Hour).Truncate(time.Second)
	if err := os.Chtimes(filepath.Join(cfgTempDir, "L"), old, old); err != nil {
		t.Fatal(err)
	}

	body = "# build 2\na.com\n"
	if err := loadList(list); err != nil {
		t.Fatal(err)
	}
	if got, ok := listChanged(list); !ok || !got.Equal(old) {
		t.Errorf("only a comment changed: got %v, want %v", got, old)
	}

	body = "# build 3\nb.com\n"
	if err := loadList(list); err != nil {
		t.Fatal(err)
	}
	if got, ok := listChanged(list); !ok || !got.After(old) {
		t.Errorf("content changed: got %v, want after %v", got, old)
	}
}

func TestLoadListBadStatus(t *testing.T) {
	cfgTempDir = t.TempDir()
	cfgFormat = formatNameOnly

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	if err := loadList(listConfig{Name: "L", URL: srv.URL}); err == nil {
		t.Fatal("expected error")
	}
	if _, err := os.Stat(filepath.Join(cfgTempDir, "L")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("list file should not exist, got %v", err)
	}
}

func TestGetLists(t *testing.T) {
	tests := []struct {
		env     map[string]string
		wantErr bool
	}{
		{map[string]string{"NLF_LIST_A": "https://example.com/a.txt"}, false},
		{map[string]string{"NLF_LIST_": "https://example.com/a.txt"}, true},
		{map[string]string{"NLF_LIST_A": ""}, true},
		{map[string]string{"NLF_LIST_A": "ftp://example.com/a.txt"}, true},
		{map[string]string{"FOO_NLF_LIST_A": "https://example.com/a.txt"}, true}, // not a list, so none configured
	}

	for _, tt := range tests {
		os.Clearenv()
		for k, v := range tt.env {
			t.Setenv(k, v)
		}
		_, err := getLists()
		if (err != nil) != tt.wantErr {
			t.Errorf("%v: err = %v, wantErr %v", tt.env, err, tt.wantErr)
		}
	}
}

func resetState() {
	blockState, appliedPaused, retryAt = map[string]switchState{}, nil, time.Time{}
	formerPaused, missingLists = nil, nil
}

func TestSetBlocking(t *testing.T) {
	cfgTempDir = t.TempDir()
	cfgTargetFile = filepath.Join(t.TempDir(), "out.txt")
	cfgBlocklists = []listConfig{{Name: "L"}}
	if err := os.WriteFile(filepath.Join(cfgTempDir, "L"), []byte("a.com\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(resetState)

	read := func() string {
		b, err := os.ReadFile(cfgTargetFile)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}

	if err := setBlocking(false); err != nil {
		t.Fatal(err)
	}
	if got := read(); got != "" {
		t.Errorf("disabled: got %q, want empty", got)
	}

	// reloads while disabled must keep the file empty
	if err := mergeLists(); err != nil {
		t.Fatal(err)
	}
	if got := read(); got != "" {
		t.Errorf("disabled reload: got %q, want empty", got)
	}

	if err := setBlocking(true); err != nil {
		t.Fatal(err)
	}
	if got := read(); got != "a.com\n" {
		t.Errorf("enabled: got %q", got)
	}
}
