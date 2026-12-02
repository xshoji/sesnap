package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/target"
	"github.com/chromedp/chromedp"
	"github.com/mark3labs/mcp-go/mcp"
)

// ---------------------------------------------------------------------------
// helper: set package-level arguments for tests
// ---------------------------------------------------------------------------

func setOutputPath(v string) { arguments.outputPath = &v }
func setProfileDir(v string) { arguments.profileDir = &v }
func setURLs(u ...string)    { urls = stringSlice(u) }

// ---------------------------------------------------------------------------
// stringSlice
// ---------------------------------------------------------------------------

func TestStringSlice_SetAndString(t *testing.T) {
	var ss stringSlice
	ss.Set("a")
	ss.Set("b")
	if got := ss.String(); got != "a, b" {
		t.Errorf("String() = %q, want %q", got, "a, b")
	}
}

func TestCaptureFlags(t *testing.T) {
	oldClicks, oldChrome, oldLogins := clickSelectors, chromeFlags, loginURLs
	oldParallel, oldTimeout := *arguments.parallel, *arguments.timeoutSeconds
	oldGroup := *arguments.sequentialPerDomain
	oldText, oldOption := *arguments.cropByText, *arguments.cropOption
	t.Cleanup(func() {
		clickSelectors, chromeFlags, loginURLs = oldClicks, oldChrome, oldLogins
		*arguments.parallel, *arguments.timeoutSeconds = oldParallel, oldTimeout
		*arguments.sequentialPerDomain = oldGroup
		*arguments.cropByText, *arguments.cropOption = oldText, oldOption
	})
	clickSelectors, chromeFlags, loginURLs = nil, nil, nil
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	for _, name := range []string{"c", "click", "C", "chrome-flag", "l", "login", "j", "parallel", "t", "timeout", "S", "sequential-per-domain", "T", "crop-by-text", "O", "crop-options"} {
		f := flag.Lookup(name)
		if f == nil {
			t.Fatalf("flag %q is not registered", name)
		}
		fs.Var(f.Value, name, "")
	}
	if err := fs.Parse([]string{
		"--click=.menu, .fallback", "--click=", "-c=.item", "--click=.menu, .fallback",
		"-C=lang=ja", "--chrome-flag=disable-extensions",
		"-l=https://first.example/login", "--login=https://second.example/login",
		"--parallel=5", "-j=2", "--timeout=91", "-t=17",
		"--sequential-per-domain=false", "-S=true",
		"--crop-by-text=合計金額", "--crop-options=height=315;border=1;highlight=1",
	}); err != nil {
		t.Fatal(err)
	}
	p, err := captureParamsFromArgs()
	if err != nil {
		t.Fatal(err)
	}
	want := []string{".menu, .fallback", ".item", ".menu, .fallback"}
	if got := p.clickSelectors; !reflect.DeepEqual(got, want) {
		t.Fatalf("clicks = %v, want %v", got, want)
	}
	if want := (stringSlice{"lang=ja", "disable-extensions"}); !reflect.DeepEqual(chromeFlags, want) {
		t.Fatalf("chrome flags = %v, want %v", chromeFlags, want)
	}
	if want := (stringSlice{"https://first.example/login", "https://second.example/login"}); !reflect.DeepEqual(loginURLs, want) {
		t.Fatalf("login URLs = %v, want %v", loginURLs, want)
	}
	if *arguments.parallel != 2 || p.timeout != 17*time.Second {
		t.Fatalf("parallel = %d, timeout = %v", *arguments.parallel, p.timeout)
	}
	if !p.sequentialPerDomain {
		t.Fatal("sequential-per-domain was not propagated")
	}
	if p.cropByText != "合計金額" || p.cropHeight != 315 || !p.cropBorder || !p.cropHighlight {
		t.Fatalf("crop flags were not propagated: %+v", p)
	}
	if err := fs.Parse([]string{"-T=請求額", "-O=height=92;border=0"}); err != nil {
		t.Fatal(err)
	}
	p, err = captureParamsFromArgs()
	if err != nil || p.cropByText != "請求額" || p.cropHeight != 92 || p.cropBorder || p.cropHighlight || p.timeout != 17*time.Second {
		t.Fatalf("crop aliases did not update crop options independently of timeout: %+v", p)
	}
}

func TestDomainGroups(t *testing.T) {
	urls := []string{
		"https://EXAMPLE.com/first", "https://other.test/",
		"http://example.com:8080/second", "https://sub.example.com/",
		"https://example.com./third", "file:///tmp/a", ":invalid", "file:///tmp/b",
	}
	for _, tc := range []struct {
		args map[string]any
		want [][]int
	}{
		{map[string]any{}, [][]int{{0}, {1}, {2}, {3}, {4}, {5}, {6}, {7}}},
		{map[string]any{"sequential_per_domain": true}, [][]int{{0, 2, 4}, {1}, {3}, {5}, {6}, {7}}},
	} {
		var req mcp.CallToolRequest
		req.Params.Arguments = tc.args
		p, err := mcpCaptureParams(req)
		if err != nil {
			t.Fatal(err)
		}
		if got := p.urlGroups(urls); !reflect.DeepEqual(got, tc.want) {
			t.Fatalf("args %v: groups = %v, want %v", tc.args, got, tc.want)
		}
	}
}

func TestMCPClicks(t *testing.T) {
	for _, tc := range []struct {
		name string
		args map[string]any
		want []string
		fail bool
	}{
		{name: "omitted", args: map[string]any{}},
		{name: "legacy", args: map[string]any{"click": ".menu"}, want: []string{".menu"}},
		{name: "ordered", args: map[string]any{"clicks": []any{".menu", ".item", ".menu"}}, want: []string{".menu", ".item", ".menu"}},
		{name: "empty", args: map[string]any{"clicks": []any{}}, want: []string{}},
		{name: "both", args: map[string]any{"click": "", "clicks": []any{}}, fail: true},
		{name: "not array", args: map[string]any{"clicks": ".menu"}, fail: true},
		{name: "not string", args: map[string]any{"clicks": []any{".menu", 1}}, fail: true},
		{name: "empty legacy", args: map[string]any{"click": ""}},
		{name: "empty selector", args: map[string]any{"clicks": []any{""}}, fail: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var req mcp.CallToolRequest
			req.Params.Arguments = tc.args
			p, err := mcpCaptureParams(req)
			if (err != nil) != tc.fail {
				t.Fatalf("error = %v, want failure %v", err, tc.fail)
			}
			if !tc.fail && !reflect.DeepEqual(p.clickSelectors, tc.want) {
				t.Fatalf("clicks = %v, want %v", p.clickSelectors, tc.want)
			}
		})
	}
}

func TestWaitForInputs(t *testing.T) {
	oldFlags, oldSelector := flag.CommandLine, arguments.waitSelector
	t.Cleanup(func() { flag.CommandLine, arguments.waitSelector = oldFlags, oldSelector })
	flag.CommandLine = flag.NewFlagSet("test", flag.ContinueOnError)
	arguments.waitSelector = defineFlagValue("a", "wait-for", "", "", flag.String, flag.StringVar)
	if err := flag.CommandLine.Parse([]string{"--wait-for=#ready"}); err != nil {
		t.Fatal(err)
	}
	if p, err := captureParamsFromArgs(); err != nil || p.waitSelector != "#ready" {
		t.Fatalf("wait-for = %q, %v", p.waitSelector, err)
	}
	var req mcp.CallToolRequest
	req.Params.Arguments = map[string]any{"wait_for": "#ready"}
	p, err := mcpCaptureParams(req)
	if err != nil || p.waitSelector != "#ready" {
		t.Fatalf("MCP wait_for = %q, %v", p.waitSelector, err)
	}
}

// ---------------------------------------------------------------------------
// outputPath
// ---------------------------------------------------------------------------

func TestOutputPath_SingleURL(t *testing.T) {
	outFile := filepath.Join(t.TempDir(), "out.png")
	setOutputPath(outFile)
	setURLs("https://example.com")
	if got := outputPath(0); got != outFile {
		t.Errorf("outputPath(0) = %q, want %q", got, outFile)
	}
}

func TestOutputPath_MultipleURLs(t *testing.T) {
	dir := t.TempDir()
	outFile := filepath.Join(dir, "out.png")
	setOutputPath(outFile)
	setURLs("https://a.com", "https://b.com", "https://c.com")

	tests := []struct {
		index int
		want  string
	}{
		{0, filepath.Join(dir, "out_001.png")},
		{1, filepath.Join(dir, "out_002.png")},
		{2, filepath.Join(dir, "out_003.png")},
	}
	for _, tt := range tests {
		if got := outputPath(tt.index); got != tt.want {
			t.Errorf("outputPath(%d) = %q, want %q", tt.index, got, tt.want)
		}
	}
}

// ---------------------------------------------------------------------------
func TestPrepareProfile(t *testing.T) {
	ordinary := t.TempDir()
	if err := os.WriteFile(filepath.Join(ordinary, "Preferences"), []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, unlock, err := prepareProfile(ordinary); err == nil {
		unlock()
		t.Fatal("ordinary Chrome profile was accepted")
	}

	dir := filepath.Join(t.TempDir(), "new-profile")
	_, unlock, err := prepareProfile(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, release, err := prepareProfile(dir); err == nil {
		release()
		t.Error("profile was opened twice")
	}
	unlock()
	_, unlock, err = prepareProfile(dir)
	if err != nil {
		t.Fatalf("reopen profile: %v", err)
	}
	unlock()
	if runtime.GOOS != "windows" {
		if err := os.Chmod(dir, 0770); err != nil {
			t.Fatal(err)
		}
		if _, release, err := prepareProfile(dir); err == nil {
			release()
			t.Fatal("group-writable profile was accepted")
		}
	}
}

// ---------------------------------------------------------------------------
// E2E tests (Chrome required)
//
// Run manually:
//   SESNAP_E2E=1 go test -v -run TestE2E
// ---------------------------------------------------------------------------

func skipUnlessE2E(t *testing.T) {
	t.Helper()
	if os.Getenv("SESNAP_E2E") == "" {
		t.Skip("Skipping E2E test; set SESNAP_E2E=1 to run")
	}
}

func startTestBrowser(t *testing.T) (context.Context, func()) {
	t.Helper()
	const maxRetries = 2
	const startupTimeout = "websocket url timeout reached"

	for retry := 0; ; retry++ {
		ctx, shutdown := newBrowserContext("", captureBrowser)
		err := chromedp.Run(ctx)
		if err == nil {
			return ctx, shutdown
		}

		// Dispose of the failed process before starting a fresh browser.
		shutdown()
		if err.Error() != startupTimeout || retry == maxRetries {
			t.Fatal(err)
		}
		t.Logf("Chrome startup timed out; retry %d/%d", retry+1, maxRetries)
	}
}

func TestE2E_SequentialClicks(t *testing.T) {
	skipUnlessE2E(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<button id="open" onclick="setTimeout(() => document.getElementById('item').hidden = false, 700)">Open</button>
<button id="item" class="item" hidden onclick="document.body.dataset.result = 'selected'; document.body.dataset.clicks = Number(document.body.dataset.clicks || 0) + 1">Select</button>
<button class="item" onclick="document.body.dataset.result = 'wrong item'">Other</button>`))
	}))
	defer srv.Close()

	browserCtx, shutdown := startTestBrowser(t)
	defer shutdown()
	ctx, cancel := context.WithTimeout(browserCtx, 20*time.Second)
	defer cancel()
	p := captureParams{windowWidth: 800, windowHeight: 600, scaleFactor: 1, clickSelectors: []string{"#open", ".item", ".item"}}
	buf, err := takeScreenshot(ctx, srv.URL, p)
	if err != nil {
		t.Fatal(err)
	}
	var result string
	if err := chromedp.Run(ctx, chromedp.Evaluate(`document.body.dataset.result + ':' + document.body.dataset.clicks`, &result)); err != nil {
		t.Fatal(err)
	}
	if result != "selected:2" || len(buf) == 0 {
		t.Fatalf("result = %q, screenshot bytes = %d", result, len(buf))
	}

	p.clickSelectors = []string{"#open", "[invalid"}
	buf, err = takeScreenshot(ctx, srv.URL, p)
	if err == nil || !strings.Contains(err.Error(), `click 2 ("[invalid")`) || len(buf) != 0 {
		t.Fatalf("expected second-click error and no screenshot: error = %v, bytes = %d", err, len(buf))
	}
}

func TestE2E_ClickNavigation(t *testing.T) {
	skipUnlessE2E(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		switch {
		case r.URL.Path == "/redirect":
			http.Redirect(w, r, "/destination", http.StatusFound)
		case r.URL.Path == "/destination" || r.Method == http.MethodPost:
			time.Sleep(1500 * time.Millisecond)
			w.Write([]byte(`<body style="margin:0;background:rgb(20,180,70)"><h1 id="ready">Destination</h1></body>`))
		case r.URL.Path == "/reload":
			w.Write([]byte(`<body style="background:red"><form method="post"><button id="go">Reload</button></form></body>`))
		case r.URL.Path == "/spa":
			w.Write([]byte(`<body style="background:red"><button id="go" onclick="document.body.innerHTML='';document.body.style.background='white';setTimeout(() => {document.body.style.background='rgb(20,180,70)';document.body.innerHTML='<h1 id=ready>Destination</h1>';},1500)">Go</button></body>`))
		case r.URL.Path == "/history":
			w.Write([]byte(`<body style="background:red"><button id="go" onclick="history.pushState({}, '', '/updated?view=2#ready');document.body.style.background='rgb(20,180,70)'">Go</button></body>`))
		default:
			w.Write([]byte(`<body style="background:red"><a id="go" href="/redirect">Go</a></body>`))
		}
	}))
	defer srv.Close()
	browserCtx, shutdown := startTestBrowser(t)
	defer shutdown()
	for _, tc := range []struct {
		name, path, waitFor, finalPath string
		clicks                         []string
	}{
		{"redirect", "/", "", "/destination", []string{"#go"}},
		{"reload", "/reload", "", "/reload", []string{"#go"}},
		{"spa", "/spa", "#ready", "/spa", []string{"#go"}},
		{"history", "/history", "", "/updated?view=2#ready", []string{"#go"}},
		{"initial_redirect", "/redirect", "#ready", "/destination", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(browserCtx, 15*time.Second)
			defer cancel()
			p := captureParams{windowWidth: 640, windowHeight: 360, scaleFactor: 1,
				clickSelectors: tc.clicks, waitSelector: tc.waitFor, showAddressBar: true}
			buf, err := takeScreenshot(ctx, srv.URL+tc.path, p)
			if err != nil {
				t.Fatal(err)
			}
			img, err := png.Decode(bytes.NewReader(buf))
			if err != nil {
				t.Fatal(err)
			}
			r, g, b, _ := img.At(320, 232).RGBA()
			if img.Bounds().Dx() != 640 || img.Bounds().Dy() != 412 || r>>8 != 20 || g>>8 != 180 || b>>8 != 70 {
				t.Fatalf("wrong destination screenshot: %v, RGB %d,%d,%d", img.Bounds(), r>>8, g>>8, b>>8)
			}
			var displayedURL string
			if err := chromedp.Run(ctx, chromedp.Evaluate(`document.querySelector('.url').textContent`, &displayedURL)); err != nil {
				t.Fatal(err)
			}
			if displayedURL != srv.URL+tc.finalPath {
				t.Fatalf("address bar = %q, want %q", displayedURL, srv.URL+tc.finalPath)
			}
		})
	}
	ctx, cancel := context.WithTimeout(browserCtx, 2*time.Second)
	defer cancel()
	p := captureParams{windowWidth: 640, windowHeight: 360, scaleFactor: 1, waitSelector: "#missing"}
	buf, err := takeScreenshot(ctx, srv.URL+"/history", p)
	if err == nil || !strings.Contains(err.Error(), `wait-for ("#missing")`) || len(buf) != 0 {
		t.Fatalf("missing wait-for must fail without a screenshot: %v, bytes=%d", err, len(buf))
	}
}

func TestE2E_ScreenshotModes(t *testing.T) {
	skipUnlessE2E(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<style>body{margin:0}button{display:block;height:20px;border:0;padding:0}#target{width:120px;height:80px;background:rgb(20,180,70);margin-top:900px}#tall{width:50px;height:20000px;background:rgb(40,60,200)}</style>
<button onclick="window.scrollTo(0,900)">Scroll</button><div id="target"></div><div id="tall"></div>`))
	}))
	defer srv.Close()
	browserCtx, shutdown := startTestBrowser(t)
	defer shutdown()
	for _, tc := range []struct {
		name, query   string
		full          bool
		width, height int
	}{
		{"viewport", "", false, 640, 480},
		{"full", "", true, 640, 16384},
		{"scrolled element", "#target", false, 240, 160},
		{"oversized element", "#tall", false, 100, 14384},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := captureParams{windowWidth: 320, windowHeight: 240, scaleFactor: 2, querySelector: tc.query, fullScreenshot: tc.full}
			if tc.query != "" {
				p.clickSelectors = []string{"button"}
			}
			buf, err := captureTab(context.Background(), browserCtx, make(chan struct{}, 1), srv.URL, p)
			if err != nil {
				t.Fatal(err)
			}
			img, err := png.Decode(bytes.NewReader(buf))
			if err != nil {
				t.Fatal(err)
			}
			if b := img.Bounds(); b.Dx() != tc.width || b.Dy() != tc.height {
				t.Fatalf("dimensions = %v, want %dx%d", b, tc.width, tc.height)
			}
			if tc.query == "#target" {
				r, g, b, _ := img.At(10, 10).RGBA()
				if r>>8 != 20 || g>>8 != 180 || b>>8 != 70 {
					t.Fatalf("wrong element pixels: %d,%d,%d", r>>8, g>>8, b>>8)
				}
			}
		})
	}
}

func TestE2E_CropByText(t *testing.T) {
	skipUnlessE2E(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write([]byte(`<style>body{margin:0} section{height:180px;padding:0 30px;font:32px/60px sans-serif}
        main{width:420px;margin-left:53px} .gap{height:620px}</style>
        <div hidden>合計金額</div>
        <section style="background:#fef1dc">合計<strong>金額</strong></section>
        <div class="gap"></div>
        <main><section style="background:#e3f5e9">合計金額</section></main>
        <section style="background:#e5ecfc">合計金額</section>`))
	}))
	defer srv.Close()
	browserCtx, shutdown := startTestBrowser(t)
	defer shutdown()
	for _, tc := range []struct {
		name, needle, selector string
		full, bar              bool
		options                string
		width                  int
		colors                 []color.RGBA
		wantError              string
	}{
		{"viewport", "合計金額", "", false, true, ";border=1;highlight=1", 640, []color.RGBA{{254, 241, 220, 255}, {227, 245, 233, 255}, {229, 236, 252, 255}}, ""},
		{"full page", "合計金額", "", true, false, "", 640, []color.RGBA{{254, 241, 220, 255}, {227, 245, 233, 255}, {229, 236, 252, 255}}, ""},
		{"element", "合計金額", "main", false, false, ";border=1;highlight=1", 420, []color.RGBA{{227, 245, 233, 255}}, ""},
		{"exclude first and third", "合計金額", "", false, false, ";border=1;ignoreindex=3,1,4", 640, []color.RGBA{{227, 245, 233, 255}}, ""},
		{"exclude all", "合計金額", "", false, false, ";ignoreindex=1,2,3", 0, nil, "all matches excluded by ignoreindex"},
		{"missing", "missing", "", false, false, "", 0, nil, `text not found in capture area: "missing"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const height = 84
			var req mcp.CallToolRequest
			req.Params.Arguments = map[string]any{
				"urls": []string{srv.URL}, "width": 640, "height": 420, "scale": 2, "wait": 0,
				"crop_by_text": tc.needle, "crop_options": "height=" + strconv.Itoa(height) + tc.options, "address_bar": tc.bar, "query": tc.selector, "full": tc.full,
			}
			result, err := mcpScreenshotHandler(browserCtx, make(chan struct{}, 1), false)(context.Background(), req)
			if err != nil || result == nil {
				t.Fatalf("result = %v, error = %v", result, err)
			}
			if tc.wantError != "" {
				if !result.IsError || !strings.Contains(result.Content[0].(mcp.TextContent).Text, tc.wantError) {
					t.Fatalf("expected error %q, got %+v", tc.wantError, result)
				}
				return
			}
			if result.IsError {
				t.Fatalf("crop failed: %+v", result.Content)
			}
			var data string
			for _, item := range result.Content {
				if img, ok := item.(mcp.ImageContent); ok {
					data = img.Data
				}
			}
			img, err := png.Decode(base64.NewDecoder(base64.StdEncoding, strings.NewReader(data)))
			if err != nil {
				t.Fatal(err)
			}
			bar := 0
			if tc.bar {
				bar = 52 * 2
				if color.RGBAModel.Convert(img.At(2, 2)) != (color.RGBA{222, 225, 230, 255}) {
					t.Fatal("address bar is missing above the page crop")
				}
			}
			if want := image.Rect(0, 0, 2*tc.width, 2*height*len(tc.colors)+bar); img.Bounds() != want {
				t.Fatalf("bounds = %v, want %v", img.Bounds(), want)
			}
			for i, want := range tc.colors {
				top := bar + 2*height*i
				if got := color.RGBAModel.Convert(img.At(760, top+height)); got != want {
					t.Errorf("match %d background = %v, want %v", i+1, got, want)
				}
				border := strings.Contains(tc.options, ";border=1") && len(tc.colors) > 1
				for _, pt := range []image.Point{{X: 10, Y: top}, {X: 0, Y: top + height}, {X: 10, Y: top + 2*height - 1}} {
					if got := color.GrayModel.Convert(img.At(pt.X, pt.Y)); (got == (color.Gray{})) != border {
						t.Errorf("match %d: border pixel at %v = %v, want border %v", i+1, pt, got, border)
					}
				}
				// A viewport crop includes main's 53 CSS px margin; an element crop excludes it.
				left := 30
				if len(tc.colors) > 1 && i == 1 {
					left += 53
				}
				x := 2 * (left - 1)
				red := color.RGBA{R: 255, A: 255}
				redRows := 0
				for y := top; y < top+2*height; y++ {
					if color.RGBAModel.Convert(img.At(x, y)) == red {
						redRows++
					}
				}
				highlight := strings.Contains(tc.options, ";highlight=1")
				if highlight && redRows < 40 || !highlight && redRows != 0 {
					t.Errorf("match %d: unexpected highlight at x=%d (%d red rows)", i+1, x, redRows)
				}
			}
		})
	}
}

func TestMCPInvalidInputs(t *testing.T) {
	for _, args := range []map[string]any{
		{"urls": []string{}}, {"urls": []string{" "}},
		{"width": 0}, {"width": 320.5}, {"height": math.Inf(1)},
		{"scale": 0}, {"scale": math.NaN()}, {"width": 9000, "scale": 2},
		{"wait": -1}, {"wait": 1e100}, {"timeout": 0},
		{"quality": 101}, {"format": "webp"}, {"output": " "},
		{"width": "320"}, {"full": "true"},
		{"sequential_per_domain": "true"},
		{"wait_for": 1}, {"wait_for": " "},
		{"crop_by_text": 1}, {"crop_by_text": " "}, {"crop_by_text": "foo\nbar"},
		{"crop_height": 12}, {"crop_options": "height=12"}, {"crop_by_text": "foo", "crop_options": 12},
		{"crop_by_text": "foo", "crop_options": "height=10.5"}, {"crop_by_text": "foo", "crop_options": "height=-1"},
		{"crop_by_text": "foo", "crop_options": "unknown=1"}, {"crop_by_text": "foo", "crop_options": "border=2"},
		{"crop_by_text": "foo", "crop_options": "highlight"}, {"crop_by_text": "foo", "crop_options": "highlight=0;highlight=1"},
		{"crop_by_text": "foo", "crop_options": "ignoreindex=1,0"}, {"crop_by_text": "foo", "crop_options": "ignoreindex=1,"},
	} {
		if _, ok := args["urls"]; !ok {
			args["urls"] = []string{"http://example.com"}
		}
		if _, ok := args["output"]; !ok {
			args["output"] = "out.png"
		}
		var req mcp.CallToolRequest
		req.Params.Arguments = args
		result, err := mcpScreenshotHandler(context.Background(), nil, true)(context.Background(), req)
		if err != nil || result == nil || !result.IsError {
			t.Fatalf("input %v: result = %v, error = %v", args, result, err)
		}
	}
}

func TestMCPCancelQueued(t *testing.T) {
	sem := make(chan struct{}, 1)
	sem <- struct{}{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var req mcp.CallToolRequest
	req.Params.Arguments = map[string]any{"urls": []string{"http://example.com"}}
	result, err := mcpScreenshotHandler(context.Background(), sem, false)(ctx, req)
	if err != nil || !result.IsError || len(sem) != 1 {
		t.Fatalf("queued cancellation: %v, %v", result, err)
	}
}

func TestE2E_DomainGroups(t *testing.T) {
	skipUnlessE2E(t)
	otherStarted := make(chan struct{}, 1)
	secondCookie := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		switch r.URL.Path {
		case "/first":
			// Another host must run while this group's first capture is active.
			select {
			case <-otherStarted:
			case <-r.Context().Done():
				return
			}
			w.Write([]byte(`<script>setTimeout(() => {
				document.cookie = 'session=ready; path=/';
				document.body.innerHTML = '<div id="ready">Logged in</div>';
			}, 200)</script>`))
			return
		case "/second":
			secondCookie <- r.Header.Get("Cookie")
		case "/other":
			otherStarted <- struct{}{}
		}
		w.Write([]byte(`<div id="ready">Ready</div>`))
	}))
	defer srv.Close()
	browserCtx, shutdown := startTestBrowser(t)
	defer shutdown()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var req mcp.CallToolRequest
	req.Params.Arguments = map[string]any{
		"urls":                  []string{srv.URL + "/first", srv.URL + "/second", strings.Replace(srv.URL, "127.0.0.1", "localhost", 1) + "/other"},
		"sequential_per_domain": true, "wait": 0, "wait_for": "#ready", "width": 320, "height": 240,
	}
	result, err := mcpScreenshotHandler(browserCtx, make(chan struct{}, 2), false)(ctx, req)
	if err != nil || result.IsError || len(result.Content) != 6 {
		t.Fatalf("grouped capture: %v, %v", result, err)
	}
	select {
	case cookie := <-secondCookie:
		if !strings.Contains(cookie, "session=ready") {
			t.Fatalf("second page opened before first page finished login: cookie = %q", cookie)
		}
	default:
		t.Fatal("second page was not opened")
	}
}

func TestE2E_MCPIsolationAndCancel(t *testing.T) {
	skipUnlessE2E(t)
	var arrivals sync.WaitGroup
	arrivals.Add(2)
	visited := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/cancel" {
			visited <- struct{}{}
		} else if r.URL.Path == "/red" || r.URL.Path == "/blue" {
			arrivals.Done()
			arrivals.Wait()
		}
		w.Header().Set("Content-Type", "text/html")
		color := "rgb(200,30,10)"
		if r.URL.Path == "/blue" {
			color = "rgb(10,40,210)"
		}
		w.Write([]byte(`<style>body{margin:0;background:` + color + `}</style>`))
	}))
	defer srv.Close()
	browserCtx, shutdown := startTestBrowser(t)
	defer shutdown()
	sem := make(chan struct{}, 2)
	handler := mcpScreenshotHandler(browserCtx, sem, false)
	var wg sync.WaitGroup
	for _, tc := range []struct {
		path      string
		width     int
		red, blue uint32
	}{{"/red", 340, 200, 10}, {"/blue", 460, 10, 210}} {
		wg.Go(func() {
			var req mcp.CallToolRequest
			req.Params.Arguments = map[string]any{"urls": []string{srv.URL + tc.path}, "width": tc.width, "height": 240, "wait": 0}
			result, err := handler(context.Background(), req)
			if err != nil || result.IsError {
				t.Errorf("%s: %v, %v", tc.path, result, err)
				return
			}
			data, err := base64.StdEncoding.DecodeString(result.Content[1].(mcp.ImageContent).Data)
			if err != nil {
				t.Error(err)
				return
			}
			img, err := png.Decode(bytes.NewReader(data))
			if err != nil {
				t.Error(err)
				return
			}
			r, _, b, _ := img.At(10, 10).RGBA()
			if img.Bounds().Dx() != tc.width || r>>8 != tc.red || b>>8 != tc.blue {
				t.Errorf("%s: wrong dimensions or page pixels: %v, %d,%d", tc.path, img.Bounds(), r>>8, b>>8)
			}
		})
	}
	wg.Wait()

	ctx, cancel := context.WithCancel(context.Background())
	var req mcp.CallToolRequest
	req.Params.Arguments = map[string]any{"urls": []string{srv.URL + "/cancel"}, "clicks": []string{"#missing"}, "wait": 0}
	done := make(chan *mcp.CallToolResult, 1)
	go func() { result, _ := handler(ctx, req); done <- result }()
	<-visited
	cancel()
	select {
	case result := <-done:
		if !result.IsError || len(sem) != 0 {
			t.Fatal("cancelled request must fail and release its capture slot")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("request cancellation did not stop capture")
	}

	req.Params.Arguments = map[string]any{"urls": []string{srv.URL, "http://127.0.0.1:0"}, "wait": 0}
	result, err := handler(context.Background(), req)
	if err != nil || !result.IsError || len(result.Content) != 3 {
		t.Fatalf("partial failure must retain image and report error: %v, %v", result, err)
	}
	req.Params.Arguments = map[string]any{"urls": []string{srv.URL}, "clicks": []string{"#missing"}, "wait": 0, "timeout": 1}
	result, err = handler(context.Background(), req)
	if err != nil || !result.IsError || !strings.Contains(result.Content[0].(mcp.TextContent).Text, "deadline exceeded") {
		t.Fatalf("missing target must hit the capture deadline: %v, %v", result, err)
	}
}

func TestE2E_SelectorEscaping(t *testing.T) {
	skipUnlessE2E(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<select id="foo:bar" data-key="a` + "`" + `${x}'" onmouseenter="document.body.dataset.hovered='yes'"><option>One</option><option selected>Two</option></select>`))
	}))
	defer srv.Close()
	browserCtx, shutdown := startTestBrowser(t)
	defer shutdown()
	ctx, cancel := context.WithTimeout(browserCtx, 20*time.Second)
	defer cancel()
	p := captureParams{windowWidth: 320, windowHeight: 240, scaleFactor: 1,
		hoverSelector: `#foo\:bar`, expandSelect: `[data-key="a` + "`" + `${x}'"]`}
	if _, err := takeScreenshot(ctx, srv.URL, p); err != nil {
		t.Fatal(err)
	}
	var result []string
	if err := chromedp.Run(ctx, chromedp.Evaluate(`[document.body.dataset.hovered, document.querySelector('.__sesnap-select-overlay').children[1].textContent]`, &result)); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(result, []string{"yes", "Two"}) {
		t.Fatalf("hover and select expansion = %v", result)
	}
	p.querySelector = `#foo\:bar`
	if _, err := takeScreenshot(ctx, srv.URL, p); err != nil {
		t.Fatal(err)
	}
}

func TestE2E_LoginProfile(t *testing.T) {
	skipUnlessE2E(t)
	logins := make(chan string, 4)
	submissions := make(chan bool, 2)
	captures := make(chan bool, 4)
	tabSessions := make(chan string, 3)
	started := map[string]chan struct{}{"first": make(chan struct{}, 1), "second": make(chan struct{}, 1)}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/first", "/second":
			if r.URL.Path == "/second" {
				http.SetCookie(w, &http.Cookie{Name: "second", Value: "signed-in", Path: "/", HttpOnly: true})
			}
			logins <- r.URL.Path
			if r.URL.Path == "/first" {
				fmt.Fprint(w, `<html><body><form action="/post-login" method="post">
					<input name="id"><input name="password" type="password"><button>Sign in</button>
				</form></body></html>`)
				return
			}
		case "/post-login":
			submissions <- r.Method == http.MethodPost && r.PostFormValue("id") == "test-user" && r.PostFormValue("password") == "test-password"
			http.SetCookie(w, &http.Cookie{Name: "first", Value: "signed-in", Path: "/", HttpOnly: true})
		case "/capture":
			// Each interactive capture must arrive before the other can finish.
			if pair := r.URL.Query().Get("pair"); pair != "" {
				started[pair] <- struct{}{}
				select {
				case <-started[r.URL.Query().Get("peer")]:
				case <-time.After(5 * time.Second):
					captures <- false
					return
				}
			}
			first, e1 := r.Cookie("first")
			second, e2 := r.Cookie("second")
			captures <- e1 == nil && e2 == nil && first.Value == "signed-in" && second.Value == "signed-in"
			fmt.Fprint(w, `<html><body><script>fetch("/tab-session?value=" +
				encodeURIComponent(sessionStorage.getItem("login") || ""));</script></body></html>`)
			return
		case "/tab-session":
			tabSessions <- r.URL.Query().Get("value")
		}
		fmt.Fprint(w, "<html><body>Login fixture</body></html>")
	}))
	defer srv.Close()
	other := httptest.NewServer(srv.Config.Handler)
	defer other.Close()

	oldArgs, oldURLs, oldLogins, oldInput := arguments, urls, loginURLs, os.Stdin
	t.Cleanup(func() { arguments, urls, loginURLs, os.Stdin = oldArgs, oldURLs, oldLogins, oldInput })
	dir := t.TempDir()
	setProfileDir(filepath.Join(dir, "new-profile"))
	setURLs(srv.URL+"/capture?pair=first&peer=second", srv.URL+"/capture?pair=second&peer=first")
	wait, parallel, sequential := 0, 2, false
	arguments.waitSeconds = &wait
	arguments.parallel = &parallel
	arguments.sequentialPerDomain = &sequential
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	confirm := func(ctx, _ context.Context) error { return readLoginEnter(ctx) }

	for _, input := range []string{"no newline", "\n"} {
		reader, writer, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		defer reader.Close()
		defer writer.Close()
		os.Stdin = reader
		output := filepath.Join(dir, "interactive.png")
		setOutputPath(output)
		// Multiple statements and a delayed Promise distinguish parsing and waiting failures.
		loginURLs = stringSlice{srv.URL + `/first;javascript:(async () => {
			if (location.pathname !== "/first") throw Error("wrong tab");
			await Promise.resolve();
			sessionStorage.setItem("login", "same-tab");
			document.querySelector("[name=id]").value = "test-user";
			document.querySelector("[name=password]").value = "test-password";
			document.querySelector("button").click();
		})()`, other.URL + "/second"}
		done := make(chan error, 1)
		go func() { done <- run(ctx, confirm) }()
		for _, want := range []string{"/first", "/second"} {
			select {
			case got := <-logins:
				if got != want {
					cancel()
					<-done
					t.Fatalf("login tab = %s, want %s", got, want)
				}
			case err := <-done:
				t.Fatalf("exited before opening %s: %v", want, err)
			case <-ctx.Done():
				<-done
				t.Fatal(ctx.Err())
			}
		}
		select {
		case ok := <-submissions:
			if !ok {
				cancel()
				<-done
				t.Fatal("login form submitted incorrect fields")
			}
		case err := <-done:
			t.Fatalf("exited before login submission: %v", err)
		case <-time.After(5 * time.Second):
			cancel()
			<-done
			t.Fatal("login form was not submitted before Enter")
		}
		_, writeErr := writer.WriteString(input)
		writer.Close()
		err = <-done
		if writeErr != nil {
			t.Fatal(writeErr)
		}
		if input == "\n" {
			if err != nil {
				t.Fatal(err)
			}
			for i := range urls {
				if _, err := os.Stat(outputPath(i)); err != nil {
					t.Fatal(err)
				}
			}
			continue
		}
		if !errors.Is(err, io.EOF) || len(captures) != 0 {
			t.Fatalf("without Enter: run error = %v, capture requests = %d", err, len(captures))
		}
	}

	loginURLs = nil
	setURLs(srv.URL + "/capture")
	setOutputPath(filepath.Join(dir, "headless.png"))
	if err := run(ctx, confirm); err != nil {
		t.Fatal(err)
	}
	if len(captures) != 3 || !<-captures || !<-captures || !<-captures {
		t.Fatal("both parallel captures and the subsequent headless capture must send both session cookies")
	}
	for range 3 {
		select {
		case got := <-tabSessions:
			if got != "" {
				t.Fatalf("capture inherited login tab session %q", got)
			}
		case <-ctx.Done():
			t.Fatal("capture page did not report its tab session")
		}
	}
}

func TestE2E_LoginClosedTabs(t *testing.T) {
	skipUnlessE2E(t)
	const (
		closeBlank = iota
		closeWindow
		quitChrome
	)
	for _, tc := range []struct {
		name       string
		closeMode  int
		noHeadless bool
	}{
		{name: "blank tab only", closeMode: closeBlank},
		{name: "whole window", closeMode: closeWindow, noHeadless: true},
		{name: "Chrome exited", closeMode: quitChrome},
	} {
		t.Run(tc.name, func(t *testing.T) {
			oldArgs, oldURLs, oldLogins, oldInput := arguments, urls, loginURLs, os.Stdin
			t.Cleanup(func() { arguments, urls, loginURLs, os.Stdin = oldArgs, oldURLs, oldLogins, oldInput })
			capture := make(chan *http.Request, 1)
			var signIn sync.Once
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/login":
					// Restored tabs must not reissue the cookie and mask a lost session.
					signIn.Do(func() { http.SetCookie(w, &http.Cookie{Name: "login", Value: "ok", Path: "/", HttpOnly: true}) })
				case "/capture":
					select {
					case capture <- r:
					default:
					}
				}
				fmt.Fprint(w, "<html><body>Login fixture</body></html>")
			}))
			defer srv.Close()
			setProfileDir("") // Both Chrome processes must share a temporary profile.
			output := filepath.Join(t.TempDir(), "capture.png")
			setOutputPath(output)
			setURLs(srv.URL + "/capture")
			loginURL := srv.URL + "/login"
			loginURLs = stringSlice{loginURL + `;javascript:if (navigator.userAgent.includes("HeadlessChrome")) throw Error("login must be visible")`}
			wait := 0
			arguments.waitSeconds, arguments.noHeadless = &wait, &tc.noHeadless
			reader, writer, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer reader.Close()
			defer writer.Close()
			os.Stdin = reader
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			err = run(ctx, func(ctx, browserCtx context.Context) error {
				c := chromedp.FromContext(browserCtx)
				exec := cdp.WithExecutor(ctx, c.Browser)
				if tc.closeMode == quitChrome {
					if err := chromedp.Cancel(browserCtx); err != nil {
						return err
					}
				} else {
					pages, err := target.GetTargets().Do(exec)
					if err != nil {
						return err
					}
					// Closing the blank tab leaves only the login page in the window.
					if err := target.CloseTarget(c.Target.TargetID).Do(exec); err != nil {
						return err
					}
					if tc.closeMode == closeWindow {
						var loginID target.ID
						for _, info := range pages {
							if info.URL == loginURL {
								loginID = info.TargetID
								break
							}
						}
						if loginID == "" {
							return errors.New("login tab not found")
						}
						if err := target.CloseTarget(loginID).Do(exec); err != nil {
							return err
						}
					}
				}
				if _, err := writer.WriteString("\n"); err != nil {
					return err
				}
				return readLoginEnter(ctx)
			})
			if err != nil {
				t.Fatal(err)
			}
			select {
			case req := <-capture:
				cookie, err := req.Cookie("login")
				if err != nil || cookie.Value != "ok" {
					t.Fatalf("capture did not inherit session cookie: %v, %v", cookie, err)
				}
				if strings.Contains(req.UserAgent(), "HeadlessChrome") == tc.noHeadless {
					t.Fatalf("capture Chrome with no-headless=%t: %s", tc.noHeadless, req.UserAgent())
				}
			default:
				t.Fatal("no capture request")
			}
			if _, err := os.Stat(output); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestLoginDomainValidation(t *testing.T) {
	for _, domain := range []string{"", "*.example.com", "https://example.com", "example.com:443", "example.com;domain:other.example"} {
		_, err := parseLogin("https://example.com/login;domain:" + domain + ";javascript:void 0")
		if err == nil || !strings.Contains(err.Error(), "domain must be a hostname") {
			t.Errorf("domain %q: %v", domain, err)
		}
	}
}

func TestE2E_LoginScriptOrigin(t *testing.T) {
	skipUnlessE2E(t)
	landed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `<html><body><form id="sign-in">Redirect destination</form></body></html>`)
	}))
	defer landed.Close()
	destination := strings.Replace(landed.URL, "127.0.0.1", "localhost", 1)
	start := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, destination, http.StatusFound)
	}))
	defer start.Close()
	ctx, closeBrowser := startTestBrowser(t)
	defer closeBrowser()
	for _, tc := range []struct{ name, option, wantErr, wantTitle string }{
		{"default", "", "origin mismatch", ""},
		{"other host", ";domain:host", "domain mismatch", ""},
		{"allowed host", ";domain:LOCALHOST", "", "script ran"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			login, err := parseLogin(start.URL + tc.option + `;javascript:if (!document.querySelector('#sign-in')) throw Error('wrong page'); document.title = "script ran";`)
			if err != nil {
				t.Fatal(err)
			}
			tab, closeTab := chromedp.NewContext(ctx)
			defer closeTab()
			err = openLoginTab(tab, closeTab, login, navigationTimeout)
			if tc.wantErr == "" && err != nil || tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("cross-origin redirect error = %v, want %q", err, tc.wantErr)
			}
			var title string
			if err := chromedp.Run(tab, chromedp.Title(&title)); err != nil || title != tc.wantTitle {
				t.Fatalf("redirect destination title = %q, want %q; error = %v", title, tc.wantTitle, err)
			}
		})
	}
}
