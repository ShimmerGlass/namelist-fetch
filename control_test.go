package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
)

const (
	allNames = "ads.com\nboth.com\nbad.com\n"
	noAds    = "both.com\nbad.com\n"
	noBad    = "ads.com\nboth.com\n"
)

type testDaemon struct {
	t     *testing.T
	clock time.Time
}

// newTestDaemon sets up a daemon with an ADS and a BAD list, which share a name.
func newTestDaemon(t *testing.T) *testDaemon {
	t.Helper()

	d := &testDaemon{t: t, clock: time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)}

	cfgTempDir = t.TempDir()
	cfgTargetFile = filepath.Join(t.TempDir(), "out.txt")
	cfgStateFile = filepath.Join(t.TempDir(), "state.json")
	cfgBlocklists = []listConfig{{Name: "ADS"}, {Name: "BAD"}}
	now = func() time.Time { return d.clock }
	resetState()
	t.Cleanup(func() {
		cfgStateFile, now = "", time.Now
		resetState()
	})

	d.writeList("ADS", "ads.com\nboth.com\n")
	d.writeList("BAD", "both.com\nbad.com\n")
	d.start()

	return d
}

// start does what a daemon start does: forget everything, load and merge.
func (d *testDaemon) start() {
	d.t.Helper()

	if err := d.restart(); err != nil {
		d.t.Fatal(err)
	}
}

// restart is start, returning the error of the first merge.
func (d *testDaemon) restart() error {
	resetState()
	loadState()
	return mergeLists()
}

func (d *testDaemon) writeList(name, content string) {
	d.t.Helper()

	if err := os.WriteFile(filepath.Join(cfgTempDir, name), []byte(content), 0o644); err != nil {
		d.t.Fatal(err)
	}
}

// pass moves the clock and does what the ticker does.
func (d *testDaemon) pass(dur time.Duration) {
	d.clock = d.clock.Add(dur)
	mergeMu.Lock()
	defer mergeMu.Unlock()
	tickLocked()
}

func (d *testDaemon) request(method, path, body string) (int, string) {
	w := httptest.NewRecorder()
	controlHandler().ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
	return w.Code, strings.TrimSpace(w.Body.String())
}

// order posts an order and expects it to be applied.
func (d *testDaemon) order(name, id string, on bool, forSeconds int) {
	d.t.Helper()

	if code, body := d.post(name, id, on, forSeconds); code != http.StatusOK {
		d.t.Fatalf("POST %s: %d %s", name, code, body)
	}
}

// post posts an order, forSeconds 0 meaning no end.
func (d *testDaemon) post(name, id string, on bool, forSeconds int) (int, string) {
	body := fmt.Sprintf(`{"order":%q,"on":%t}`, id, on)
	if forSeconds != 0 {
		body = fmt.Sprintf(`{"order":%q,"on":%t,"for":%d}`, id, on, forSeconds)
	}
	return d.request(http.MethodPost, "/v1/switches/"+name, body)
}

// switches returns the switches as reported, each as eg. "off 60s #id (why)".
func (d *testDaemon) switches() map[string]string {
	d.t.Helper()

	code, body := d.request(http.MethodGet, "/v1/switches", "")
	var res struct {
		Switches map[string]switchStatus `json:"switches"`
	}
	if err := json.Unmarshal([]byte(body), &res); err != nil || code != http.StatusOK {
		d.t.Fatalf("GET: %d %q: %v", code, body, err)
	}

	got := map[string]string{}
	for name, s := range res.Switches {
		desc := "off"
		if s.On {
			desc = "on"
		}
		if s.Left != nil {
			desc += fmt.Sprintf(" %ds", *s.Left)
		}
		if s.Order != "" {
			desc += " #" + s.Order
		}
		if s.Why != "" {
			desc += " (" + s.Why + ")"
		}
		if !s.Available {
			desc += " unavailable"
		}
		got[name] = desc
	}
	return got
}

// expect checks the three switches and the target file.
func (d *testDaemon) expect(blocking, ads, bad, output string) {
	d.t.Helper()

	want := map[string]string{"blocking": blocking, "list-ads": ads, "list-bad": bad}
	if got := d.switches(); !maps.Equal(got, want) {
		d.t.Errorf("switches = %q, want %q", got, want)
	}

	d.expectOutput(output)
}

func (d *testDaemon) expectOutput(want string) {
	d.t.Helper()

	b, err := os.ReadFile(cfgTargetFile)
	if err != nil {
		d.t.Fatal(err)
	}
	if string(b) != want {
		d.t.Errorf("output = %q, want %q", b, want)
	}
}

const (
	allOff     = " (" + whyAllPaused + ")"
	notWritten = " (" + whyNotWritten + ")"
)

func TestOrders(t *testing.T) {
	tests := []struct {
		name string
		run  func(d *testDaemon)

		blocking, ads, bad, output string
	}{
		{"list alone", func(d *testDaemon) {
			d.order("list-ads", "a", false, 0)
		}, "on", "off #a", "on", noAds},
		{"other list alone", func(d *testDaemon) {
			d.order("list-bad", "a", false, 0)
		}, "on", "on", "off #a", noBad},
		{"name on two lists stays while one is in force", func(d *testDaemon) {
			d.order("list-bad", "a", false, 0)
			d.order("list-ads", "b", false, 0)
		}, "on", "off #b", "off #a", ""},
		{"global pause", func(d *testDaemon) {
			d.order("blocking", "a", false, 60)
		}, "off 60s #a", "on" + allOff, "on" + allOff, ""},
		{"global pause keeps the lists' own", func(d *testDaemon) {
			d.order("list-ads", "a", false, 0)
			d.order("blocking", "b", false, 0)
			d.order("blocking", "c", true, 0)
		}, "on #c", "off #a", "on", noAds},
		{"list paused and resumed during a global pause", func(d *testDaemon) {
			d.order("blocking", "a", false, 0)
			d.order("list-ads", "b", false, 0)
			d.order("list-bad", "c", false, 0)
			d.order("list-bad", "d", true, 0)
		}, "off #a", "off #b" + allOff, "on #d" + allOff, ""},
		{"list pause ends during a global pause", func(d *testDaemon) {
			d.order("blocking", "a", false, 0)
			d.order("list-ads", "b", false, 60)
			d.pass(time.Minute)
		}, "off #a", "on #b" + allOff, "on" + allOff, ""},
		{"list end keeps running during a global pause", func(d *testDaemon) {
			d.order("list-ads", "a", false, 120)
			d.order("blocking", "b", false, 60)
			d.pass(time.Minute)
		}, "on #b", "off 60s #a", "on", noAds},
		{"same order twice", func(d *testDaemon) {
			d.order("list-ads", "a", false, 60)
			d.pass(30 * time.Second)
			d.order("list-ads", "a", false, 60)
		}, "on", "off 30s #a", "on", noAds},
		{"order ids are per switch", func(d *testDaemon) {
			d.order("list-ads", "a", false, 0)
			d.order("list-bad", "a", false, 0)
		}, "on", "off #a", "off #a", ""},
		{"older order after a newer one is new", func(d *testDaemon) {
			d.order("list-ads", "a", false, 60)
			d.order("list-ads", "b", true, 0)
			d.order("list-ads", "a", false, 60)
		}, "on", "off 60s #a", "on", noAds},
		{"an ended pause does not start again", func(d *testDaemon) {
			d.order("list-ads", "a", false, 60)
			d.pass(time.Minute)
			d.order("list-ads", "a", false, 60)
		}, "on", "on #a", "on", allNames},
		{"pause end rounds up", func(d *testDaemon) {
			d.order("blocking", "a", false, 60)
			d.pass(time.Minute - time.Millisecond)
		}, "off 1s #a", "on" + allOff, "on" + allOff, ""},
		{"restart with a mixed state", func(d *testDaemon) {
			d.order("blocking", "a", false, 60)
			d.order("list-ads", "b", false, 120)
			d.order("list-bad", "c", true, 0)
			d.pass(30 * time.Second)
			d.start()
		}, "off 30s #a", "off 90s #b" + allOff, "on #c" + allOff, ""},
		{"pauses end while stopped", func(d *testDaemon) {
			d.order("blocking", "a", false, 60)
			d.order("list-ads", "b", false, 7200)
			d.clock = d.clock.Add(time.Hour)
			d.start()
			// saved, so that a clock that is behind at the next start cannot revive the pause
			d.clock = d.clock.Add(-time.Hour)
			d.start()
		}, "on #a", "off 7200s #b", "on", noAds},
		{"reload during a pause", func(d *testDaemon) {
			d.order("list-ads", "a", false, 0)
			d.writeList("BAD", "new.com\n")
			reloadLists()
		}, "on", "off #a", "on", "new.com\n"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := newTestDaemon(t)
			tt.run(d)
			d.expect(tt.blocking, tt.ads, tt.bad, tt.output)
		})
	}
}

func TestTargetOnlyWrittenWhenListsChange(t *testing.T) {
	d := newTestDaemon(t)
	untouched := func(step func()) {
		t.Helper()
		if err := os.WriteFile(cfgTargetFile, []byte("untouched"), 0o644); err != nil {
			t.Fatal(err)
		}
		step()
		d.expectOutput("untouched")
	}

	d.order("list-ads", "a", false, 60)
	untouched(func() { d.order("list-ads", "b", false, 1800) })
	d.order("blocking", "c", false, 0)
	untouched(func() {
		d.order("list-bad", "d", false, 60)
		d.pass(time.Hour)
		d.order("list-ads", "e", false, 0)
	})
	// both lists paused: the global switch changes nothing in the file
	d.order("list-bad", "f", false, 0)
	untouched(func() { d.order("blocking", "g", true, 0) })
	if got := gaugeValue(t, metricBlockingEnabled); got != 1 {
		t.Errorf("blocking gauge = %v", got)
	}

	// what was not written is saved all the same
	d.start()
	d.expect("on #g", "off #e", "off #f", "")
}

func TestPausesEndingTogetherWriteOnce(t *testing.T) {
	d := newTestDaemon(t)
	d.order("blocking", "a", false, 60)
	d.order("list-ads", "b", false, 60)
	d.order("list-bad", "c", false, 30)

	logs := &bytes.Buffer{}
	logger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(logs, nil)))
	defer slog.SetDefault(logger)

	d.pass(time.Minute)
	if got := strings.Count(logs.String(), "lists merged"); got != 1 {
		t.Errorf("%d writes, want 1", got)
	}
	d.expect("on #a", "on #b", "on #c", allNames)
}

func TestRemovedAndAddedList(t *testing.T) {
	d := newTestDaemon(t)
	d.order("list-ads", "a", false, 0)
	d.order("list-bad", "b", false, 0)

	cfgBlocklists = []listConfig{{Name: "ADS"}, {Name: "NEW"}}
	d.writeList("NEW", "new.com\n")
	d.start()
	want := map[string]string{"blocking": "on", "list-ads": "off #a", "list-new": "on"}
	if got := d.switches(); !maps.Equal(got, want) {
		t.Errorf("switches = %q, want %q", got, want)
	}
	d.expectOutput("new.com\n")

	// the removed list is gone from the file at the next save, and blocks if it comes back
	d.order("list-new", "c", true, 0)
	cfgBlocklists = []listConfig{{Name: "ADS"}, {Name: "BAD"}}
	d.start()
	d.expect("on", "off #a", "on", noAds)
}

func gaugeValue(t *testing.T, g prometheus.Gauge) float64 {
	t.Helper()

	m := &dto.Metric{}
	if err := g.Write(m); err != nil {
		t.Fatal(err)
	}
	return m.GetGauge().GetValue()
}

func TestPauseMetrics(t *testing.T) {
	d := newTestDaemon(t)
	reloadLists()
	d.order("list-ads", "a", false, 0)

	size := func(name string) float64 { return gaugeValue(t, metricListSize.WithLabelValues(name)) }
	enabled := func(name string) float64 { return gaugeValue(t, metricListEnabled.WithLabelValues(name)) }
	expect := func(blocking, ads, bad float64) {
		t.Helper()
		got := []float64{gaugeValue(t, metricBlockingEnabled), enabled("ADS"), enabled("BAD")}
		if want := []float64{blocking, ads, bad}; !slices.Equal(got, want) {
			t.Errorf("enabled = %v, want %v", got, want)
		}
	}

	expect(1, 0, 1)
	d.order("blocking", "b", false, 0)
	expect(0, 0, 0)

	// a reload during the pause counts what is cached, also when the fetch fails
	d.writeList("ADS", "a.com\nb.com\nc.com\n")
	reloadLists()
	if size("ADS") != 3 || size("BAD") != 2 {
		t.Errorf("ADS=%v BAD=%v, want 3 and 2", size("ADS"), size("BAD"))
	}
}

func TestLoadStateCorrupt(t *testing.T) {
	tests := []struct {
		name    string
		prepare func() error
	}{
		{"garbage", func() error { return os.WriteFile(cfgStateFile, []byte("{paused"), 0o644) }},
		{"empty", func() error { return os.WriteFile(cfgStateFile, nil, 0o644) }},
		{"null", func() error { return os.WriteFile(cfgStateFile, []byte("null"), 0o644) }},
		{"partly wrong", func() error {
			return os.WriteFile(cfgStateFile, []byte(`{"list-ads":{"paused":true},"list-bad":1}`), 0o644)
		}},
		{"unreadable", func() error { return os.Mkdir(cfgStateFile, 0o755) }},
		{"missing", func() error { return nil }},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := newTestDaemon(t)
			if err := tt.prepare(); err != nil {
				t.Fatal(err)
			}
			d.start()
			d.expect("on", "on", "on", allNames)
		})
	}
}

// block makes writing path fail, until the returned function is called.
func block(t *testing.T, path string) func() {
	t.Helper()

	if err := os.MkdirAll(filepath.Join(path+".tmp", "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	return func() {
		if err := os.RemoveAll(path + ".tmp"); err != nil {
			t.Fatal(err)
		}
	}
}

func TestOrderFailure(t *testing.T) {
	for _, name := range []string{"blocking", "list-bad"} {
		for _, file := range []string{"target", "state"} {
			t.Run(name+" "+file, func(t *testing.T) {
				d := newTestDaemon(t)
				d.order("list-ads", "a", false, 60)
				saved, err := os.ReadFile(cfgStateFile)
				if err != nil {
					t.Fatal(err)
				}

				path := cfgTargetFile
				if file == "state" {
					path = cfgStateFile
				}
				unblock := block(t, path)

				code, body := d.post(name, "b", false, 0)
				if code != http.StatusInternalServerError || body != `{"error":"the order could not be applied, see the daemon log"}` {
					t.Errorf("got %d %s", code, body)
				}
				d.expect("on", "off 60s #a", "on", noAds)
				if got, _ := os.ReadFile(cfgStateFile); string(got) != string(saved) {
					t.Errorf("state file = %s, want %s", got, saved)
				}

				// the same order can be tried again
				unblock()
				d.order(name, "b", false, 0)
				if got := d.switches()[name]; got != "off #b" {
					t.Errorf("%s = %q", name, got)
				}
			})
		}
	}
}

func TestOrderFailureWithoutTargetWrite(t *testing.T) {
	d := newTestDaemon(t)
	d.order("blocking", "a", false, 0)
	block(t, cfgStateFile)

	if code, body := d.post("list-ads", "b", false, 0); code != http.StatusInternalServerError {
		t.Errorf("got %d %s", code, body)
	}
	d.expect("off #a", "on"+allOff, "on"+allOff, "")
}

func TestPauseEndWriteFailure(t *testing.T) {
	d := newTestDaemon(t)
	d.order("list-bad", "a", false, 0)
	d.order("list-ads", "b", false, 60)
	unblock := block(t, cfgTargetFile)
	d.pass(time.Minute)

	// only on the switch it is about
	d.expect("on", "off #b"+notWritten, "off #a", "")

	// it wins over the global pause being in force
	unblock()
	d.pass(retryInterval)
	d.order("blocking", "c", false, 60)
	unblock = block(t, cfgTargetFile)
	d.pass(time.Minute)
	d.expect("off #c"+notWritten, "on #b"+allOff, "off #a"+allOff, "")

	unblock()
	d.pass(retryInterval)
	d.expect("on #c", "on #b", "off #a", noBad)
}

func TestOrderWritesTargetNeverWritten(t *testing.T) {
	d := newTestDaemon(t)
	appliedPaused = nil
	d.order("blocking", "a", false, 0)
	d.expect("off #a", "on"+allOff, "on"+allOff, "")
}

func TestFirstMergeFailureAfterRestart(t *testing.T) {
	tests := []struct {
		name   string
		paused bool
		output string
	}{
		{"saved pause", true, noAds},
		{"no saved pause", false, allNames},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := newTestDaemon(t)
			ads, adsGauge := "on", 1.0
			if tt.paused {
				d.order("list-ads", "a", false, 0)
				ads, adsGauge = "off #a", 0
			}
			unblock := block(t, cfgTargetFile)
			// as in a new process
			metricBlockingEnabled.Set(0)
			metricListEnabled.Reset()
			if err := d.restart(); err == nil {
				t.Fatal("expected the merge to fail")
			}

			if got := gaugeValue(t, metricBlockingEnabled); got != 1 {
				t.Errorf("blocking gauge = %v", got)
			}
			if got := gaugeValue(t, metricListEnabled.WithLabelValues("ADS")); got != adsGauge {
				t.Errorf("list gauge = %v, want %v", got, adsGauge)
			}
			d.expect("on"+notWritten, ads+notWritten, "on"+notWritten, tt.output)

			// a later successful merge clears why
			unblock()
			reloadLists()
			d.expect("on", ads, "on", tt.output)
		})
	}
}

func TestListNeverDownloaded(t *testing.T) {
	const none = " (" + whyNoList + ")"

	d := newTestDaemon(t)
	enabled := func(name string, want float64) {
		t.Helper()
		if got := gaugeValue(t, metricListEnabled.WithLabelValues(name)); got != want {
			t.Errorf("%s gauge = %v, want %v", name, got, want)
		}
	}
	remove := func(name string) {
		t.Helper()
		if err := os.Remove(filepath.Join(cfgTempDir, name)); err != nil {
			t.Fatal(err)
		}
	}

	remove("ADS")
	d.start()
	d.expect("on", "on"+none, "on", "both.com\nbad.com\n")
	enabled("ADS", 0)
	enabled("BAD", 1)

	// a paused list is told too, and does not count for the global switch
	d.order("list-ads", "a", false, 0)
	d.expect("on", "off #a"+none, "on", "both.com\nbad.com\n")

	remove("BAD")
	d.start()
	d.expect("on ("+whyNoLists+")", "off #a"+none, "on"+none, "")
	enabled("BAD", 0)

	d.order("list-bad", "b", false, 0)
	d.expect("on", "off #a"+none, "off #b"+none, "")

	d.order("list-ads", "c", true, 0)
	d.order("list-bad", "d", true, 0)
	d.order("blocking", "e", false, 0)
	d.expect("off #e", "on #c"+allOff, "on #d"+allOff, "")

	d.order("blocking", "f", true, 0)
	d.writeList("ADS", "ads.com\nboth.com\n")
	d.writeList("BAD", "both.com\nbad.com\n")
	reloadLists()
	d.expect("on #f", "on #c", "on #d", allNames)
	enabled("ADS", 1)
	enabled("BAD", 1)
}

// A pause that ended while stopped is still in the file until it is written.
func TestFirstMergeFailureAfterPauseEndedWhileStopped(t *testing.T) {
	d := newTestDaemon(t)
	d.order("list-ads", "a", false, 60)
	d.order("blocking", "b", false, 60)
	d.clock = d.clock.Add(time.Hour)
	unblock := block(t, cfgTargetFile)
	if err := d.restart(); err == nil {
		t.Fatal("expected the merge to fail")
	}

	d.expect("off #b"+notWritten, "off #a"+notWritten, "on"+notWritten, "")
	for _, g := range []prometheus.Gauge{metricBlockingEnabled, metricListEnabled.WithLabelValues("BAD")} {
		if got := gaugeValue(t, g); got != 0 {
			t.Errorf("gauge = %v, want 0", got)
		}
	}

	unblock()
	reloadLists()
	d.expect("on #b", "on #a", "on", allNames)
}

func TestMetricsSetByLoad(t *testing.T) {
	for _, control := range []bool{true, false} {
		d := newTestDaemon(t)
		d.order("list-ads", "a", false, 0)
		ads := 0.0
		if !control {
			cfgStateFile, ads = "", 1
		}

		// as in a new process
		resetState()
		metricBlockingEnabled.Set(0)
		metricListEnabled.Reset()
		loadState()

		got := []float64{
			gaugeValue(t, metricBlockingEnabled),
			gaugeValue(t, metricListEnabled.WithLabelValues("ADS")),
			gaugeValue(t, metricListEnabled.WithLabelValues("BAD")),
		}
		if want := []float64{1, ads, 1}; !slices.Equal(got, want) {
			t.Errorf("control %v: enabled = %v, want %v", control, got, want)
		}
	}
}

func TestLoadedPauseWithinItsLength(t *testing.T) {
	tests := []struct {
		name  string
		state string // of list-ads, the clock being at 2000-01-01T00:00:00Z
		want  string
	}{
		{"clock behind", `{"paused":true,"until":"2000-01-02T00:00:00Z","for":60}`, "off 60s"},
		{"less left than the length", `{"paused":true,"until":"2000-01-01T00:00:30Z","for":60}`, "off 30s"},
		{"length over the maximum", `{"paused":true,"until":"2001-01-01T00:00:00Z","for":9000000000000000000}`, "off 604800s"},
		{"no length", `{"paused":true,"until":"2000-01-02T00:00:00Z"}`, "on"},
		{"no end", `{"paused":true}`, "off"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := newTestDaemon(t)
			if err := os.WriteFile(cfgStateFile, []byte(`{"list-ads":`+tt.state+`}`), 0o644); err != nil {
				t.Fatal(err)
			}
			d.start()
			if got := d.switches()["list-ads"]; got != tt.want {
				t.Errorf("list-ads = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestLimitedPauseIsSaved(t *testing.T) {
	d := newTestDaemon(t)
	d.order("list-ads", "a", false, 60)
	d.clock = d.clock.Add(-time.Hour)
	d.start()
	d.clock = d.clock.Add(30 * time.Second)
	d.start()
	d.expect("on", "off 30s #a", "on", noAds)
}

func TestLeftAtLeastOne(t *testing.T) {
	d := newTestDaemon(t)
	d.order("blocking", "a", false, 60)

	mergeMu.Lock()
	defer mergeMu.Unlock()
	// at the end and well past it, without the tick that ends the pause
	for range 2 {
		d.clock = d.clock.Add(time.Minute)
		if s := statusLocked(switchBlocking); s.Left == nil || *s.Left != 1 {
			t.Errorf("left = %v, want 1", s.Left)
		}
	}
}

func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()

	logs := &bytes.Buffer{}
	logger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(logs, nil)))
	t.Cleanup(func() { slog.SetDefault(logger) })
	return logs
}

func TestStateDirSyncFailureIsNotASaveError(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can open any directory")
	}

	d := newTestDaemon(t)
	dir := filepath.Dir(cfgStateFile)
	// writable but cannot be opened for the sync
	if err := os.Chmod(dir, 0o300); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	logs := captureLogs(t)

	d.order("list-ads", "a", false, 0)
	if !strings.Contains(logs.String(), "failed to sync the state directory") {
		t.Errorf("logs = %s", logs)
	}
}

func TestSwitchChangedLog(t *testing.T) {
	d := newTestDaemon(t)
	logs := captureLogs(t)

	d.order("list-ads", "a", false, 0)
	d.order("list-ads", "b", true, 0)
	if strings.Contains(logs.String(), "until=") {
		t.Errorf("logs = %s", logs)
	}

	d.order("list-ads", "c", false, 60)
	if !strings.Contains(logs.String(), "until=") {
		t.Errorf("logs = %s", logs)
	}
}

func TestErrorMessages(t *testing.T) {
	tests := []struct {
		body, want string
	}{
		{``, "invalid body: not JSON"},
		{`{"order"`, "invalid body: not JSON"},
		{`nope`, "invalid body: not JSON"},
		{`[]`, "invalid body: not an object"},
		{`{"order":1}`, "invalid body: wrong type for order"},
		{`{"order":"a","on":"no"}`, "invalid body: wrong type for on"},
		{`{"order":"a","on":false,"for":1.5}`, "invalid body: wrong type for for"},
		{`{"extra":1}`, `invalid body: unknown field "extra"`},
		{`{"` + strings.Repeat("é", 100) + `":1}`, `invalid body: unknown field "` + strings.Repeat("é", 40) + `"`},
		{`{"a\nb":1}`, `invalid body: unknown field "a\nb"`},
	}

	d := newTestDaemon(t)
	for _, tt := range tests {
		_, body := d.request(http.MethodPost, "/v1/switches/blocking", tt.body)
		var res map[string]string
		if err := json.Unmarshal([]byte(body), &res); err != nil || res["error"] != tt.want {
			t.Errorf("%.40q: got %s, want %q", tt.body, body, tt.want)
		}
	}
}

func TestControlValidation(t *testing.T) {
	long := strings.Repeat("a", 64)

	tests := []struct {
		method, path, body string
		want               int
	}{
		{"POST", "/v1/switches/blocking", `{"order":"` + long + `","on":false,"for":604800}`, 200},
		{"POST", "/v1/switches/blocking", `{"order":"A_z-9","on":false,"for":1}`, 200},
		{"POST", "/v1/switches/blocking", ``, 400},
		{"POST", "/v1/switches/blocking", `null`, 400},
		{"POST", "/v1/switches/blocking", `{"order":"a","on":false,"extra":1}`, 400},
		{"POST", "/v1/switches/blocking", `{"order":"a","on":false}{}`, 400},
		{"POST", "/v1/switches/blocking", `{"order":"a"}`, 400},
		{"POST", "/v1/switches/blocking", `{"on":false}`, 400},
		{"POST", "/v1/switches/blocking", `{"order":"` + long + `a","on":false}`, 400},
		{"POST", "/v1/switches/blocking", `{"order":"a b","on":false}`, 400},
		{"POST", "/v1/switches/blocking", `{"order":"a","on":false,"for":0}`, 400},
		{"POST", "/v1/switches/blocking", `{"order":"a","on":false,"for":604801}`, 400},
		{"POST", "/v1/switches/blocking", `{"order":"a","on":false,"for":1.5}`, 400},
		{"POST", "/v1/switches/blocking", `{"order":"a","on":true,"for":60}`, 400},
		{"POST", "/v1/switches/blocking", `{"order":"a","on":false}` + strings.Repeat(" ", 4096), 400},
		{"POST", "/v1/switches/list-ads", `{"order":"a","on":false,"for":60}`, 200},
		{"POST", "/v1/switches/list-ADS", `{"order":"a","on":false}`, 404},
		{"POST", "/v1/switches/list-ads", `{"order":"a","on":true,"for":60}`, 400},
		{"POST", "/v1/switches/other", `{"order":"a","on":false}`, 404},
		{"GET", "/v1/other", ``, 404},
		{"PUT", "/v1/switches/blocking", ``, 405},
		{"GET", "/v1/switches/blocking", ``, 405},
		{"POST", "/v1/switches", ``, 405},
	}

	for _, tt := range tests {
		d := newTestDaemon(t)
		code, body := d.request(tt.method, tt.path, tt.body)
		if code != tt.want {
			t.Errorf("%s %s %.80q: got %d %s, want %d", tt.method, tt.path, tt.body, code, body, tt.want)
		}
		if tt.want == 400 {
			if !strings.HasPrefix(body, `{"error":`) {
				t.Errorf("%.80q: body %s", tt.body, body)
			}
			d.expect("on", "on", "on", allNames)
		}
	}
}

func TestControlExcludesMQTT(t *testing.T) {
	tests := []struct {
		name    string
		env     map[string]string
		wantErr bool
	}{
		{"control", map[string]string{envControlListenAddr: ":1"}, false},
		{"mqtt", map[string]string{envMQTTURL: "tcp://localhost:1883"}, false},
		{"both", map[string]string{envControlListenAddr: ":1", envMQTTURL: "tcp://localhost:1883"}, true},
	}

	t.Cleanup(func() { cfgControlListenAddr, cfgStateFile, cfgMQTTURL = "", "", "" })

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			os.Clearenv()
			t.Setenv("NLF_LIST_A", "https://example.com/a.txt")
			t.Setenv(envTargetFile, "out")
			t.Setenv(envTempDir, t.TempDir())
			t.Setenv(envStateFile, filepath.Join(t.TempDir(), "state"))
			for k, v := range tt.env {
				t.Setenv(k, v)
			}

			if err := loadConfig(); (err != nil) != tt.wantErr {
				t.Errorf("err = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func TestControlConfig(t *testing.T) {
	state := filepath.Join(t.TempDir(), "new", "dir", "s")
	notDir := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(notDir, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	readOnly := t.TempDir()
	if err := os.Chmod(readOnly, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(readOnly, 0o700) })
	control := map[string]string{envControlListenAddr: ":1", envStateFile: state}
	withState := func(path string) map[string]string {
		return map[string]string{envControlListenAddr: ":1", envStateFile: path}
	}

	tests := []struct {
		name      string
		env       map[string]string
		lists     []string
		wantState string
		wantErr   bool
	}{
		{name: "nothing set"},
		{name: "state file alone is not used", env: map[string]string{envStateFile: state}},
		{name: "control", env: control, lists: []string{"ADS", "My_List-2", strings.Repeat("a", 27)}, wantState: state},
		{name: "state directory cannot be created", env: withState(filepath.Join(notDir, "s")), wantErr: true},
		{name: "no state file", env: map[string]string{envControlListenAddr: ":1"}, wantErr: true},
		{name: "name too long", env: control, lists: []string{strings.Repeat("a", 28)}, wantErr: true},
		{name: "bad character", env: control, lists: []string{"a.b"}, wantErr: true},
		{name: "same switch name", env: control, lists: []string{"ADS", "ads"}, wantErr: true},
		{name: "names are free without control", lists: []string{"a.b", "ADS", "ads"}},
	}

	t.Cleanup(func() { cfgControlListenAddr, cfgStateFile = "", "" })

	if os.Geteuid() != 0 {
		t.Setenv(envControlListenAddr, ":1")
		t.Setenv(envStateFile, filepath.Join(readOnly, "s"))
		if err := loadControlConfig(); err == nil {
			t.Error("expected a read only state directory to fail")
		}
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for _, k := range []string{envControlListenAddr, envStateFile} {
				t.Setenv(k, tt.env[k])
			}
			cfgBlocklists = nil
			for _, name := range tt.lists {
				cfgBlocklists = append(cfgBlocklists, listConfig{Name: name})
			}

			err := loadControlConfig()
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if err == nil && cfgStateFile != tt.wantState {
				t.Errorf("state = %q", cfgStateFile)
			}
		})
	}
}
