package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"html"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"image/png"
	"log"
	"math"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/cdproto/page"
	cdpruntime "github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

// stringSlice implements flag.Value to accept multiple -u flags.
type stringSlice []string

func (s *stringSlice) String() string { return strings.Join(*s, ", ") }
func (s *stringSlice) Set(v string) error {
	*s = append(*s, v)
	return nil
}

// version is set at build time via ldflags.
var version = "dev"

const (
	Req                  = "\x1b[33m(required)\x1b[0m "
	UsageDummy           = "########"
	defaultWidth   int64 = 1280
	defaultHeight  int64 = 860
	defaultWait          = 3
	defaultQuality       = 80
	cropMargin           = 180 // CSS pixels above and below the matched line
	cropOptionHelp       = "Semicolon-separated options for cropping by text: height=200;border=1;highlight=1;ignoreindex=1,2,3 (height in CSS pixels, 0 uses the default margin; border and highlight: 0 or 1; ignoreindex skips 1-based matches)"
	// maxPhysicalDim is Chrome's GPU texture limit in physical pixels.
	// The actual CSS pixel limit depends on deviceScaleFactor.
	maxPhysicalDim       int64 = 16384
	cleanupTimeout             = 10 * time.Second
	navigationTimeout          = 10 * time.Second
	captureTimeout             = 60 * time.Second
	clickDelay                 = 500 * time.Millisecond
	maxWaitSeconds             = int64(math.MaxInt64 / int64(time.Second))
	loginScriptSeparator       = ";javascript:"
	loginDomainSeparator       = ";domain:"
)

var (
	loginHostname      = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]*[a-z0-9])?(?:\.[a-z0-9](?:[a-z0-9-]*[a-z0-9])?)*$`)
	commandDescription = "A fast, multi-page screenshot tool that requires only Chrome. Use -p for a dedicated profile and -l for manual login before capture.\n  Device scale factor can be changed via -C \"device-scale-factor=1.0\" (default: 2.0 Retina).\n  Custom DNS resolution via -C \"host-resolver-rules=MAP example.com 127.0.0.1\"."
	urls               stringSlice
	loginURLs          stringSlice
	chromeFlags        stringSlice
	clickSelectors     stringSlice
	deviceScaleFactor  = 2.0
	arguments          = struct {
		outputPath          *string
		querySelector       *string
		profileDir          *string
		waitSeconds         *int
		windowWidth         *int64
		windowHeight        *int64
		hoverSelector       *string
		expandSelect        *string
		fullScreenshot      *bool
		showAddressBar      *bool
		debug               *bool
		noHeadless          *bool
		parallel            *int
		mcpMode             *bool
		timeoutSeconds      *int
		waitSelector        *string
		sequentialPerDomain *bool
		cropByText          *string
		cropOption          *string
	}{
		defineFlagValue("o", "output" /*       */, "" /*               */, Req+"Output path of screenshot (with multiple URLs, auto-numbered: <base>_001.png, _002.png, ...)", flag.String, flag.StringVar),
		defineFlagValue("q", "query" /*        */, "" /*               */, "Query selector. Screenshot the first matching element. ( e.g. -q=\".className#id\" )", flag.String, flag.StringVar),
		defineFlagValue("p", "profile" /*      */, "" /*               */, "Dedicated Chrome user-data directory. Created if missing and reused on later runs", flag.String, flag.StringVar),
		defineFlagValue("w", "wait" /*         */, defaultWait /*      */, "Wait seconds after page navigation before taking screenshot", flag.Int, flag.IntVar),
		defineFlagValue("W", "width" /*        */, defaultWidth /*     */, "Viewport width (affects page layout, e.g. responsive design). Without -q, this is the output image width", flag.Int64, flag.Int64Var),
		defineFlagValue("H", "height" /*       */, defaultHeight /*    */, "Viewport height (affects page layout, e.g. responsive design). Without -q, this is the output image height", flag.Int64, flag.Int64Var),
		defineFlagValue("e", "hover" /*        */, "" /*               */, "Hover over the first element matching the CSS selector before capture (e.g. -e=\".tooltip-trigger\")", flag.String, flag.StringVar),
		defineFlagValue("s", "expand-select" /**/, "" /*               */, "Expand <select> elements as HTML dropdown overlay before capture. Use CSS selector or \"*\" for all (e.g. -s=\"select#country\", -s=\"*\")", flag.String, flag.StringVar),
		defineFlagValue("f", "full" /*         */, false /*            */, "Enable full screenshot mode", flag.Bool, flag.BoolVar),
		defineFlagValue("b", "address-bar" /*  */, false /*            */, "Add browser-style address bar to the top of screenshot", flag.Bool, flag.BoolVar),
		defineFlagValue("d", "debug" /*        */, false /*            */, "Enable debug mode", flag.Bool, flag.BoolVar),
		defineFlagValue("n", "no-headless" /*  */, false /*            */, "Disable headless mode", flag.Bool, flag.BoolVar),
		defineFlagValue("j", "parallel" /*     */, runtime.NumCPU() /* */, "Max number of parallel tabs for screenshot capture", flag.Int, flag.IntVar),
		defineFlagValue("m", "mcp" /*          */, false /*            */, "Run as MCP (Model Context Protocol) server over stdio", flag.Bool, flag.BoolVar),
		defineFlagValue("t", "timeout", int(captureTimeout/time.Second), "Timeout seconds per URL, including navigation and interactions", flag.Int, flag.IntVar),
		defineFlagValue("a", "wait-for", "", "Wait for the first element matching this CSS selector to become visible after clicks, before capture", flag.String, flag.StringVar),
		defineFlagValue("S", "sequential-per-domain", false, "Capture URLs with the same hostname sequentially in input order; different hostnames remain parallel", flag.Bool, flag.BoolVar),
		defineFlagValue("T", "crop-by-text", "", "Find rendered HTML text and stack a crop for each match", flag.String, flag.StringVar),
		defineFlagValue("O", "crop-options", "", cropOptionHelp, flag.String, flag.StringVar),
	}
)

// captureParams holds per-request screenshot parameters, decoupled from global flags.
type captureParams struct {
	windowWidth         int64
	windowHeight        int64
	waitSeconds         int
	querySelector       string
	clickSelectors      []string
	waitSelector        string
	hoverSelector       string
	expandSelect        string
	fullScreenshot      bool
	showAddressBar      bool
	scaleFactor         float64
	timeout             time.Duration
	sequentialPerDomain bool
	cropByText          string
	cropHeight          int
	cropBorder          bool
	cropHighlight       bool
	cropIgnored         map[int]bool
}

func captureParamsFromArgs() (captureParams, error) {
	// Empty flags retain the legacy no-click behavior.
	var selectors []string
	for _, sel := range clickSelectors {
		if sel != "" {
			selectors = append(selectors, sel)
		}
	}
	p := captureParams{
		windowWidth:         *arguments.windowWidth,
		windowHeight:        *arguments.windowHeight,
		waitSeconds:         *arguments.waitSeconds,
		querySelector:       *arguments.querySelector,
		clickSelectors:      selectors,
		waitSelector:        *arguments.waitSelector,
		hoverSelector:       *arguments.hoverSelector,
		expandSelect:        *arguments.expandSelect,
		fullScreenshot:      *arguments.fullScreenshot,
		showAddressBar:      *arguments.showAddressBar,
		scaleFactor:         deviceScaleFactor,
		timeout:             time.Duration(*arguments.timeoutSeconds) * time.Second,
		sequentialPerDomain: *arguments.sequentialPerDomain,
		cropByText:          *arguments.cropByText,
	}
	err := p.parseCropOption(*arguments.cropOption)
	return p, err
}

func (p *captureParams) parseCropOption(raw string) error {
	if raw == "" {
		return nil
	}
	if p.cropByText == "" {
		return fmt.Errorf("crop options require text to match")
	}
	seen := make(map[string]bool)
	for part := range strings.SplitSeq(raw, ";") {
		key, value, ok := strings.Cut(part, "=")
		key, value = strings.TrimSpace(key), strings.TrimSpace(value)
		if !ok || seen[key] {
			return fmt.Errorf("invalid or repeated crop option: %q", part)
		}
		seen[key] = true
		switch key {
		case "height":
			n, err := strconv.ParseInt(value, 10, 32)
			if err != nil || n < 0 {
				return fmt.Errorf("crop height must be a nonnegative integer of at most %d", math.MaxInt32)
			}
			p.cropHeight = int(n)
		case "border", "highlight":
			if value != "0" && value != "1" {
				return fmt.Errorf("crop %s must be 0 or 1", key)
			}
			if key == "border" {
				p.cropBorder = value == "1"
			} else {
				p.cropHighlight = value == "1"
			}
		case "ignoreindex":
			p.cropIgnored = make(map[int]bool)
			for item := range strings.SplitSeq(value, ",") {
				index, err := strconv.Atoi(strings.TrimSpace(item))
				if err != nil || index < 1 {
					return fmt.Errorf("%s requires positive integers: %q", key, item)
				}
				p.cropIgnored[index] = true
			}
		default:
			return fmt.Errorf("unknown crop option: %q", key)
		}
	}
	return nil
}

// urlGroups preserves input order within each host without occupying capture slots while queued.
func (p captureParams) urlGroups(urls []string) [][]int {
	var groups [][]int
	hosts := make(map[string]int)
	for i, raw := range urls {
		u, err := url.Parse(raw)
		host := ""
		if err == nil && p.sequentialPerDomain {
			host = strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
		}
		if host != "" {
			if group, ok := hosts[host]; ok {
				groups[group] = append(groups[group], i)
				continue
			}
			hosts[host] = len(groups)
		}
		groups = append(groups, []int{i})
	}
	return groups
}

func (p captureParams) validate() error {
	if math.IsNaN(p.scaleFactor) || math.IsInf(p.scaleFactor, 0) || p.scaleFactor <= 0 {
		return fmt.Errorf("scale must be finite and greater than zero")
	}
	if p.windowWidth < 1 || p.windowHeight < 1 ||
		p.windowWidth > maxPhysicalDim || p.windowHeight > maxPhysicalDim ||
		float64(p.windowWidth)*p.scaleFactor > float64(maxPhysicalDim) ||
		float64(p.windowHeight)*p.scaleFactor > float64(maxPhysicalDim) {
		return fmt.Errorf("viewport dimensions must be positive and fit within %d CSS and physical pixels", maxPhysicalDim)
	}
	if p.waitSeconds < 0 || int64(p.waitSeconds) > maxWaitSeconds {
		return fmt.Errorf("wait is out of range")
	}
	if p.waitSelector != "" && strings.TrimSpace(p.waitSelector) == "" {
		return fmt.Errorf("wait-for selector must not be blank")
	}
	if p.cropByText != "" && (strings.TrimSpace(p.cropByText) == "" || strings.ContainsAny(p.cropByText, "\r\n")) {
		return fmt.Errorf("crop text must be nonblank and on one line")
	}
	for i, sel := range p.clickSelectors {
		if strings.TrimSpace(sel) == "" {
			return fmt.Errorf("click %d: selector must not be empty", i+1)
		}
	}
	return nil
}

func init() {
	defineFlagSlice("u", "url", Req+"URL (can be specified multiple times, e.g. -u \"https://xxxx/\" -u \"https://yyyy/\")", &urls)
	defineFlagSlice("l", "login", "Open a login URL; repeat for multiple URLs. Use URL[;domain:HOST];javascript:CODE to run a script. Press Enter to capture", &loginURLs)
	defineFlagSlice("C", "chrome-flag", "Extra Chrome flag as key=value (can be specified multiple times, e.g. -C \"lang=ja\" -C \"disable-extensions\").", &chromeFlags)
	defineFlagSlice("c", "click", "Click the first matching element before capture; repeat to click selectors in order (e.g. -c .menu-button -c .menu-item)", &clickSelectors)
	flag.Usage = customUsage(commandDescription)
}

func main() {
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	// Restore default signal handling after the first signal; a second forces exit.
	stopOnSignal := context.AfterFunc(ctx, stop)
	err := run(ctx, confirmLogin)
	stopOnSignal()
	stop()
	if err != nil {
		log.Print(err)
		os.Exit(1)
	}
}

// run owns the browser and profile for both CLI and MCP execution.
func run(ctx context.Context, confirm func(context.Context, context.Context) error) error {
	if *arguments.parallel < 1 {
		return fmt.Errorf("parallel must be at least 1")
	}
	if *arguments.timeoutSeconds < 1 || int64(*arguments.timeoutSeconds) > maxWaitSeconds {
		return fmt.Errorf("timeout is out of range")
	}
	for _, cf := range chromeFlags {
		k, v, _ := strings.Cut(cf, "=")
		if k == "device-scale-factor" {
			f, err := strconv.ParseFloat(v, 64)
			if err != nil {
				return fmt.Errorf("invalid device-scale-factor: %q", v)
			}
			deviceScaleFactor = f
		}
	}
	params, err := captureParamsFromArgs()
	if err != nil {
		return err
	}
	if err := params.validate(); err != nil {
		return err
	}
	if *arguments.mcpMode && len(loginURLs) != 0 {
		return fmt.Errorf("--login is only available in CLI mode")
	}
	logins := make([]loginPage, len(loginURLs))
	for i, raw := range loginURLs {
		login, err := parseLogin(raw)
		if err != nil {
			return fmt.Errorf("login %d: %w", i+1, err)
		}
		logins[i] = login
	}
	if !*arguments.mcpMode {
		if len(urls) == 0 || strings.TrimSpace(*arguments.outputPath) == "" {
			flag.Usage()
			return fmt.Errorf("-u and -o are required")
		}
		for _, u := range urls {
			if strings.TrimSpace(u) == "" {
				return fmt.Errorf("URLs must not be empty")
			}
		}
	}

	if err := ctx.Err(); err != nil {
		return err
	}
	profileDir, unlock, err := prepareProfile(*arguments.profileDir)
	if err != nil {
		return err
	}
	defer unlock()
	if len(logins) != 0 {
		if profileDir == "" {
			profileDir, err = os.MkdirTemp("", "sesnap-login-")
			if err != nil {
				return fmt.Errorf("create temporary login profile: %w", err)
			}
			defer os.RemoveAll(profileDir)
		}
		if err := loginBeforeCapture(ctx, profileDir, logins, params.timeout, confirm); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	browserCtx, shutdown := newBrowserContext(profileDir, captureBrowser)
	defer shutdown()
	// Allocate on the root context; cancelling an allocation context kills Chrome.
	if err := chromedp.Run(browserCtx); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	sem := make(chan struct{}, *arguments.parallel)
	if *arguments.mcpMode {
		return runMCPServer(ctx, browserCtx, sem)
	}
	logSettings(profileDir)
	results := make(chan error, len(urls))
	for _, group := range params.urlGroups(urls) {
		go func() {
			for _, i := range group {
				u := urls[i]
				log.Printf("[%d/%d] capturing: %s", i+1, len(urls), u)
				buf, err := captureTab(ctx, browserCtx, sem, u, params)
				if err == nil {
					err = saveImage(outputPath(i), buf)
				}
				if err != nil {
					err = fmt.Errorf("capture %s: %w", u, err)
				}
				results <- err
			}
		}()
	}
	var failures []error
	for range urls {
		if err := <-results; err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

type loginPage struct {
	url    string
	origin string
	domain string
	script string
}

func parseLogin(raw string) (loginPage, error) {
	address, script, hasScript := strings.Cut(raw, loginScriptSeparator)
	login := loginPage{script: script}
	if hasScript {
		var hasDomain bool
		address, login.domain, hasDomain = strings.Cut(address, loginDomainSeparator)
		login.domain = strings.ToLower(login.domain)
		if hasDomain && !loginHostname.MatchString(login.domain) {
			return loginPage{}, fmt.Errorf("domain must be a hostname without a scheme, port, or wildcard")
		}
		if strings.TrimSpace(script) == "" {
			return loginPage{}, fmt.Errorf("script must not be empty")
		}
	}
	login.url, login.origin = address, urlOrigin(address)
	if login.origin == "" {
		return loginPage{}, fmt.Errorf("URL must be an absolute HTTP(S) URL")
	}
	return login, nil
}

func urlOrigin(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return ""
	}
	host := strings.ToLower(u.Host)
	if (u.Scheme == "http" && u.Port() == "80") || (u.Scheme == "https" && u.Port() == "443") {
		host = strings.TrimSuffix(host, ":"+u.Port())
	}
	return u.Scheme + "://" + host
}

func openLoginTab(tab context.Context, closeTab context.CancelFunc, login loginPage, timeout time.Duration) error {
	// The first Run binds CDP events to this context until the tab closes.
	timer := time.AfterFunc(navigationTimeout, closeTab)
	err := chromedp.Run(tab, chromedp.ActionFunc(func(ctx context.Context) error {
		return navigate(ctx, login.url)
	}))
	if !timer.Stop() {
		return context.DeadlineExceeded
	}
	if err != nil || login.script == "" {
		return err
	}

	scriptCtx, cancel := context.WithTimeout(tab, timeout)
	defer cancel()
	if err := chromedp.Run(scriptCtx, page.BringToFront(), loginScript(login)); err != nil {
		return fmt.Errorf("run script: %w", err)
	}
	return nil
}

func loginScript(login loginPage) chromedp.Action {
	origin, _ := json.Marshal(login.origin)
	domain, _ := json.Marshal(login.domain)
	script, _ := json.Marshal(login.script)
	// Check and execute in the same document, including after asynchronous waits.
	expression := fmt.Sprintf(`(async () => {
		const domain = %s;
		const checkLocation = () => {
			const {hostname, protocol, origin} = window.location;
			if (domain) {
				if ((protocol !== "http:" && protocol !== "https:") || hostname !== domain)
					throw new Error("login script domain mismatch");
			} else if (origin !== %s) {
				throw new Error("login script origin mismatch");
			}
		};
		checkLocation();
		if (document.readyState !== "complete") {
			await new Promise(resolve => window.addEventListener("load", resolve, {once: true}));
		}
		await new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)));
		checkLocation();
		await (0, eval)(%s);
	})()`, domain, origin, script)
	return chromedp.Evaluate(expression, nil, func(p *cdpruntime.EvaluateParams) *cdpruntime.EvaluateParams {
		return p.WithAwaitPromise(true)
	})
}

func confirmLogin(ctx, _ context.Context) error {
	if err := flushTerminalInput(os.Stdin); err != nil {
		return fmt.Errorf("--login requires an interactive terminal: %w", err)
	}
	fmt.Fprintln(os.Stderr, "Finish signing in, then press Enter here to start capture. You can close the Chrome window first.")
	return readLoginEnter(ctx)
}

func readLoginEnter(ctx context.Context) error {
	input := bufio.NewReader(os.Stdin)
	entered := make(chan error, 1)
	go func() {
		_, err := input.ReadString('\n')
		entered <- err
	}()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-entered:
		if err != nil {
			return fmt.Errorf("could not read Enter confirmation: %w", err)
		}
		return ctx.Err()
	}
}

func loginBeforeCapture(ctx context.Context, profileDir string, logins []loginPage, timeout time.Duration, confirm func(context.Context, context.Context) error) error {
	if err := initLoginPreferences(profileDir); err != nil {
		return fmt.Errorf("initialize login profile preferences: %w", err)
	}
	browserCtx, shutdown := newBrowserContext(profileDir, loginBrowser)
	defer shutdown()
	if err := chromedp.Run(browserCtx); err != nil {
		return fmt.Errorf("start login Chrome: %w", err)
	}

	for i, login := range logins {
		tab, closeTab := chromedp.NewContext(browserCtx)
		defer closeTab()
		stop := context.AfterFunc(ctx, closeTab)
		defer stop()
		if err := openLoginTab(tab, closeTab, login, timeout); err != nil {
			return fmt.Errorf("login URL %d: %w", i+1, err)
		}
	}
	return confirm(ctx, browserCtx)
}

func initLoginPreferences(profileDir string) error {
	dir := filepath.Join(profileDir, "Default")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	path := filepath.Join(dir, "Preferences")
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}

	// Chrome ignores --restore-last-session on a new profile. The explicit
	// startup preference keeps session cookies when its last window closes.
	const restoreLastSession = `{"session":{"restore_on_startup":1}}`
	_, writeErr := f.WriteString(restoreLastSession)
	if err := errors.Join(writeErr, f.Close()); err != nil {
		return errors.Join(err, os.Remove(path))
	}
	return nil
}

func saveImage(path string, buf []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return fmt.Errorf("create output directory: %w", err)
	}
	if err := os.WriteFile(path, buf, 0644); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	log.Printf("saved screenshot: %s", path)
	return nil
}

// captureTab gives every URL its own tab and propagates request cancellation.
func captureTab(ctx, browserCtx context.Context, sem chan struct{}, url string, p captureParams) ([]byte, error) {
	select {
	case sem <- struct{}{}:
		defer func() { <-sem }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	tabCtx, tabCancel := chromedp.NewContext(browserCtx)
	defer tabCancel()
	timeout := p.timeout
	if timeout == 0 {
		timeout = captureTimeout
	}
	tabCtx, cancel := context.WithTimeout(tabCtx, timeout)
	defer cancel()
	stop := context.AfterFunc(ctx, cancel)
	defer stop()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return takeScreenshot(tabCtx, url, p)
}

// outputPath returns the output file path for the i-th URL.
// Single URL: uses -o as-is. Multiple URLs: <base>_001.png, _002.png, ...
func outputPath(index int) string {
	if len(urls) == 1 {
		return *arguments.outputPath
	}
	ext := filepath.Ext(*arguments.outputPath)
	base := strings.TrimSuffix(*arguments.outputPath, ext)
	return fmt.Sprintf("%s_%03d%s", base, index+1, ext)
}

// prepareProfile only opens directories initialized by sesnap or still empty.
func prepareProfile(path string) (string, func(), error) {
	if path == "" {
		return "", func() {}, nil
	}
	dir, err := filepath.Abs(path)
	if err != nil {
		return "", nil, err
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", nil, fmt.Errorf("create profile directory: %w", err)
	}
	if err := checkProfileOwner(dir); err != nil {
		return "", nil, fmt.Errorf("unsafe profile directory %s: %w", dir, err)
	}
	const lockName, markerName = ".sesnap.lock", ".sesnap-profile"
	lock := filepath.Join(dir, lockName)
	if err := os.Mkdir(lock, 0700); err != nil {
		return "", nil, fmt.Errorf("lock profile (in use or stale lock): %w", err)
	}
	unlock := func() {
		if err := os.Remove(lock); err != nil {
			log.Printf("unlock profile: %v", err)
		}
	}
	marker := filepath.Join(dir, markerName)
	if info, err := os.Lstat(marker); err == nil && info.Mode().IsRegular() {
		return dir, unlock, nil
	}
	entries, err := os.ReadDir(dir)
	if err == nil && len(entries) != 1 {
		err = fmt.Errorf("%s is not a sesnap profile; choose an empty or new directory", dir)
	}
	if err == nil {
		err = os.WriteFile(marker, nil, 0600)
	}
	if err != nil {
		unlock()
		return "", nil, err
	}
	return dir, unlock, nil
}

type browserMode int

const (
	captureBrowser browserMode = iota
	loginBrowser
)

// newBrowserContext creates a chromedp browser context with the configured options.
// An empty userDataDir lets chromedp use a temporary profile.
// Returns the context and a shutdown function that can be called multiple times safely.
func newBrowserContext(userDataDir string, mode browserMode) (context.Context, func()) {
	opts := append(chromedp.DefaultExecAllocatorOptions[:],
		chromedp.Flag("headless", !*arguments.noHeadless),
		chromedp.Flag("disable-gpu", true),
		chromedp.Flag("no-first-run", true),
		chromedp.Flag("no-default-browser-check", true),
	)
	if path := os.Getenv("SESNAP_CHROME_PATH"); path != "" {
		opts = append(opts, chromedp.ExecPath(path))
	}

	// Apply extra Chrome flags from -C options
	for _, cf := range chromeFlags {
		k, v, _ := strings.Cut(cf, "=")
		if v == "" {
			opts = append(opts, chromedp.Flag(k, true))
		} else {
			opts = append(opts, chromedp.Flag(k, v))
		}
	}

	if userDataDir != "" {
		opts = append(opts,
			chromedp.Flag("user-data-dir", userDataDir),
			chromedp.Flag("restore-last-session", true),
		)
	}
	if userDataDir != "" && *arguments.profileDir != "" {
		opts = append(opts,
			chromedp.Flag("use-mock-keychain", false),
			chromedp.Flag("password-store", "keychain"),
		)
	}
	if mode == loginBrowser {
		opts = append(opts, chromedp.Flag("headless", false))
	}

	allocCtx, allocCancel := chromedp.NewExecAllocator(context.Background(), opts...)

	var ctxOpts []chromedp.ContextOption
	if *arguments.debug {
		ctxOpts = append(ctxOpts, chromedp.WithDebugf(log.Printf))
	} else {
		ctxOpts = append(ctxOpts, chromedp.WithLogf(log.Printf))
	}

	browserCtx, browserCancel := chromedp.NewContext(allocCtx, ctxOpts...)

	var once sync.Once
	shutdown := func() {
		once.Do(func() {
			closeCtx, closeCancel := context.WithTimeout(browserCtx, cleanupTimeout)
			defer closeCancel()
			if c := chromedp.FromContext(browserCtx); c.Browser != nil && browserCtx.Err() == nil {
				// Give Chrome a chance to save session cookies before reusing the profile.
				if err := chromedp.Cancel(closeCtx); err != nil {
					log.Printf("graceful browser close failed: %v", err)
				}
			}
			browserCancel()
			allocCancel()
		})
	}

	return browserCtx, shutdown
}

// takeScreenshot navigates to the URL and captures a screenshot.
// All chromedp actions run in a single Run call to avoid race conditions
// when multiple tabs operate concurrently.
func takeScreenshot(ctx context.Context, url string, p captureParams) ([]byte, error) {
	if err := p.validate(); err != nil {
		return nil, err
	}
	// Build and execute all tasks in one Run call
	tasks := chromedp.Tasks{
		emulation.SetDeviceMetricsOverride(
			p.windowWidth,
			p.windowHeight,
			p.scaleFactor,
			false,
		),
		chromedp.ActionFunc(func(ctx context.Context) error { return navigate(ctx, url) }),
		chromedp.Sleep(time.Duration(p.waitSeconds) * time.Second),
	}

	// Wait for each target so earlier clicks can reveal later targets.
	for i, sel := range p.clickSelectors {
		tasks = append(tasks,
			chromedp.ActionFunc(func(ctx context.Context) error {
				err := clickAndWait(ctx, sel)
				if err != nil {
					return fmt.Errorf("click %d (%q): %w", i+1, sel, err)
				}
				return nil
			}),
		)
	}
	if p.waitSelector != "" {
		tasks = append(tasks, chromedp.ActionFunc(func(ctx context.Context) error {
			if err := chromedp.WaitVisible(p.waitSelector, chromedp.ByQuery).Do(ctx); err != nil {
				return fmt.Errorf("wait-for (%q): %w", p.waitSelector, err)
			}
			return nil
		}))
	}
	// Hover action before capture (e.g. trigger tooltip or :hover style)
	if p.hoverSelector != "" {
		sel := p.hoverSelector
		tasks = append(tasks,
			chromedp.WaitVisible(sel, chromedp.ByQuery),
			chromedp.ActionFunc(func(ctx context.Context) error {
				var coords []float64
				literal, _ := json.Marshal(sel)
				if err := chromedp.Evaluate(
					`(function(){var r=document.querySelector(`+string(literal)+`).getBoundingClientRect();return[r.left+r.width/2,r.top+r.height/2]})()`,
					&coords,
				).Do(ctx); err != nil {
					return err
				}
				return input.DispatchMouseEvent(input.MouseMoved, coords[0], coords[1]).Do(ctx)
			}),
			chromedp.Sleep(300*time.Millisecond),
		)
	}
	// Expand <select> elements as HTML dropdown overlays
	if p.expandSelect != "" {
		sel := p.expandSelect
		tasks = append(tasks,
			chromedp.ActionFunc(func(ctx context.Context) error {
				return expandSelectElements(ctx, sel)
			}),
			chromedp.Sleep(100*time.Millisecond),
		)
	}

	var buf []byte
	switch {
	case p.fullScreenshot:
		tasks = append(tasks, chromedp.ActionFunc(func(ctx context.Context) error {
			data, err := captureFullPage(ctx, p)
			if err != nil {
				return err
			}
			buf = data
			return nil
		}))
	case p.querySelector != "":
		qs := p.querySelector
		tasks = append(tasks,
			chromedp.WaitVisible(qs, chromedp.ByQuery),
			chromedp.ActionFunc(func(ctx context.Context) error {
				data, err := captureElement(ctx, qs, p)
				if err != nil {
					return err
				}
				buf = data
				return nil
			}),
		)
	default:
		tasks = append(tasks, chromedp.ActionFunc(func(ctx context.Context) error {
			data, err := captureRegion(ctx, p, nil)
			if err != nil {
				return err
			}
			buf = data
			return nil
		}))
	}

	var captureURL string
	if p.showAddressBar {
		tasks = append(tasks, chromedp.Evaluate(`location.href`, &captureURL))
	}
	if err := chromedp.Run(ctx, tasks); err != nil {
		return nil, err
	}
	if p.showAddressBar {
		combined, err := addAddressBar(ctx, captureURL, buf, p.scaleFactor)
		if err != nil {
			return nil, err
		}
		buf = combined
	}
	return buf, nil
}

// Track the main frame before clicking so slow responses and redirects are not missed.
func clickAndWait(ctx context.Context, selector string) error {
	if err := chromedp.WaitVisible(selector, chromedp.ByQuery).Do(ctx); err != nil {
		return err
	}
	tree, err := page.GetFrameTree().Do(ctx)
	if err != nil {
		return err
	}
	listenCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var mu sync.Mutex
	var loading bool
	chromedp.ListenTarget(listenCtx, func(event any) {
		mu.Lock()
		defer mu.Unlock()
		switch e := event.(type) {
		case *page.EventFrameStartedLoading:
			if e.FrameID == tree.Frame.ID {
				loading = true
			}
		case *page.EventFrameStoppedLoading:
			if e.FrameID == tree.Frame.ID {
				loading = false
			}
		}
	})
	if err := (chromedp.Tasks{chromedp.Click(selector, chromedp.ByQuery), chromedp.Sleep(clickDelay)}).Do(ctx); err != nil {
		return err
	}
	waitCtx, waitCancel := context.WithTimeout(ctx, navigationTimeout)
	defer waitCancel()
	for {
		mu.Lock()
		pending := loading
		mu.Unlock()
		if !pending {
			return nil
		}
		if err := chromedp.Sleep(100 * time.Millisecond).Do(waitCtx); err != nil {
			return fmt.Errorf("wait for navigation: %w", err)
		}
	}
}

// navigate waits for this loader to commit and parse, not for all resources to load.
func navigate(ctx context.Context, url string) error {
	ctx, cancel := context.WithTimeout(ctx, navigationTimeout)
	defer cancel()
	frameID, loaderID, errorText, _, err := page.Navigate(url).Do(ctx)
	if err != nil {
		return err
	}
	if errorText != "" {
		return fmt.Errorf("navigate %s: %s", url, errorText)
	}
	for {
		tree, err := page.GetFrameTree().Do(ctx)
		if err != nil {
			return err
		}
		if tree.Frame.ID == frameID && (loaderID == "" || tree.Frame.LoaderID == loaderID) {
			var state string
			if err := chromedp.Evaluate(`document.readyState`, &state).Do(ctx); err != nil {
				return err
			}
			if state == "interactive" || state == "complete" {
				return nil
			}
		}
		if err := chromedp.Sleep(100 * time.Millisecond).Do(ctx); err != nil {
			return fmt.Errorf("wait for navigation %s: %w", url, err)
		}
	}
}

// captureFullPage resizes the viewport to the full page dimensions and takes
// a normal viewport screenshot. This avoids captureBeyondViewport which is
// unreliable when multiple tabs capture concurrently.
func captureFullPage(ctx context.Context, p captureParams) ([]byte, error) {
	var dims []int64
	if err := chromedp.Evaluate(
		`[document.documentElement.scrollWidth, Math.max(document.documentElement.scrollHeight, document.body.scrollHeight)]`,
		&dims,
	).Do(ctx); err != nil {
		return nil, err
	}
	w := max(p.windowWidth, dims[0])
	h := dims[1]
	if err := emulation.SetDeviceMetricsOverride(
		clampDim(w, p.scaleFactor), clampDim(h, p.scaleFactor), p.scaleFactor, false,
	).Do(ctx); err != nil {
		return nil, err
	}
	return captureRegion(ctx, p, nil)
}

// captureElement expands the viewport to contain the target element, then
// captures it with a clip rect. This avoids captureBeyondViewport which is
// unreliable when multiple tabs capture concurrently.
// Caller must ensure the selector is already present/visible (e.g. via WaitVisible).
func captureElement(ctx context.Context, selector string, p captureParams) ([]byte, error) {
	x, y, w, h, err := getElementRect(ctx, selector)
	if err != nil {
		return nil, err
	}
	// Reset scroll so document-coordinate clips stay within the resized viewport.
	if err := chromedp.Evaluate(`window.scrollTo({left:0,top:0,behavior:'instant'})`, nil).Do(ctx); err != nil {
		return nil, err
	}
	// Expand viewport so the element is fully visible
	needW := max(p.windowWidth, int64(math.Ceil(x+w)))
	needH := max(p.windowHeight, int64(math.Ceil(y+h)))
	if err := emulation.SetDeviceMetricsOverride(
		clampDim(needW, p.scaleFactor), clampDim(needH, p.scaleFactor), p.scaleFactor, false,
	).Do(ctx); err != nil {
		return nil, err
	}
	// Re-read rect after viewport resize (layout may shift)
	x, y, w, h, err = getElementRect(ctx, selector)
	if err != nil {
		return nil, err
	}
	rx, ry := math.Round(x), math.Round(y)
	width := min(math.Round(w+x-rx), float64(clampDim(needW, p.scaleFactor))-rx)
	height := min(math.Round(h+y-ry), float64(clampDim(needH, p.scaleFactor))-ry)
	if rx < 0 || ry < 0 || width <= 0 || height <= 0 {
		return nil, fmt.Errorf("element is outside the capture viewport")
	}
	return captureRegion(ctx, p, &page.Viewport{
		X: rx, Y: ry,
		Width:  width,
		Height: height,
		Scale:  1,
	})
}

// captureViewport takes a PNG screenshot of the current viewport.
// If clip is non-nil, only the specified region is captured.
func captureViewport(ctx context.Context, clip *page.Viewport) ([]byte, error) {
	action := page.CaptureScreenshot().WithFormat(page.CaptureScreenshotFormatPng).WithCaptureBeyondViewport(false)
	if clip != nil {
		action = action.WithClip(clip)
	}
	return action.Do(ctx)
}

func captureRegion(ctx context.Context, p captureParams, clip *page.Viewport) ([]byte, error) {
	if p.cropByText == "" {
		return captureViewport(ctx, clip)
	}
	selector := ""
	if clip != nil {
		selector = p.querySelector
	}
	args, _ := json.Marshal([]any{p.cropByText, selector, p.fullScreenshot || clip != nil})
	// Keep the last match in a tab-local closure so the selection can be cleared for every capture.
	iterator, exception, err := cdpruntime.Evaluate(`(([text, selector, fixedViewport]) => {
		const root = selector ? document.querySelector(selector) : document.body;
		const selection = window.getSelection();
		let previous = document.createRange();
		previous.selectNodeContents(root);
		previous.collapse(true);
		return (x, y, w, h) => {
			selection.removeAllRanges();
			selection.addRange(previous);
			while (window.find(text, true, false, false, false, false, false)) {
				if (!selection.rangeCount) return null;
				const match = selection.getRangeAt(0).cloneRange();
				selection.removeAllRanges();
				if (!root.contains(match.commonAncestorContainer) || match.collapsed) return null;
				previous = match;
				let r = match.getBoundingClientRect();
				if (fixedViewport) {
					window.scrollTo({top: 0, left: 0, behavior: 'instant'});
				} else {
					const scroll = window.scrollY;
					window.scrollBy({top: (r.top + r.bottom - innerHeight) / 2, behavior: 'instant'});
					const moved = match.getBoundingClientRect();
					if (moved.bottom <= 0 || moved.top >= innerHeight) {
						window.scrollTo({top: scroll, behavior: 'instant'});
					}
				}
				r = match.getBoundingClientRect();
				if (r.width > 0 && r.height > 0 && r.right > x && r.left < x + (w || innerWidth) &&
					r.bottom > y && r.top < y + (h || innerHeight)) {
					return {left: r.left - x, top: r.top - y, right: r.right - x, bottom: r.bottom - y};
				}
				selection.addRange(previous);
			}
			selection.removeAllRanges();
			return null;
		};
	})(` + string(args) + `)`).Do(ctx)
	if err != nil {
		return nil, err
	}
	if exception != nil {
		return nil, fmt.Errorf("initialize text search: %w", exception)
	}
	defer func() { _ = cdpruntime.ReleaseObject(iterator.ObjectID).Do(ctx) }()

	var x, y, w, h float64
	if clip != nil {
		x, y, w, h = clip.X, clip.Y, clip.Width, clip.Height
	}
	var strips []*image.RGBA
	var totalHeight, matchIndex int
	stroke := max(1, int(math.Round(p.scaleFactor)))
	advance := fmt.Sprintf("function() { return this(%f,%f,%f,%f); }", x, y, w, h)
	for {
		result, exception, err := cdpruntime.CallFunctionOn(advance).
			WithObjectID(iterator.ObjectID).WithReturnByValue(true).Do(ctx)
		if err != nil {
			return nil, err
		}
		if exception != nil {
			return nil, fmt.Errorf("search HTML text: %w", exception)
		}
		var match *struct{ Left, Top, Right, Bottom float64 }
		if err := json.Unmarshal(result.Value, &match); err != nil {
			return nil, err
		}
		if match == nil {
			break
		}
		matchIndex++
		if p.cropIgnored[matchIndex] {
			continue
		}
		buf, err := captureViewport(ctx, clip)
		if err != nil {
			return nil, err
		}
		img, err := png.Decode(bytes.NewReader(buf))
		if err != nil {
			return nil, err
		}
		w, h := img.Bounds().Dx(), img.Bounds().Dy()
		top := max(0, int(math.Floor((match.Top-cropMargin)*p.scaleFactor)))
		bottom := min(h, int(math.Ceil((match.Bottom+cropMargin)*p.scaleFactor)))
		if p.cropHeight > 0 {
			height := int(min(float64(h), max(1, math.Round(float64(p.cropHeight)*p.scaleFactor))))
			top = min(max(0, int(math.Floor(((match.Top+match.Bottom)*p.scaleFactor-float64(height))/2))), h-height)
			bottom = top + height
		}
		totalHeight += bottom - top
		if int64(w)*int64(totalHeight) > maxPhysicalDim*maxPhysicalDim {
			return nil, fmt.Errorf("cropped image is too large; reduce crop height or narrow the search")
		}
		strip := image.NewRGBA(image.Rect(0, 0, w, bottom-top))
		draw.Draw(strip, strip.Bounds(), img, image.Pt(0, top), draw.Src)
		if p.cropHighlight {
			// Convert the match from capture CSS pixels to this strip's physical pixels.
			r := image.Rect(int(math.Floor(match.Left*p.scaleFactor)), int(math.Floor(match.Top*p.scaleFactor))-top,
				int(math.Ceil(match.Right*p.scaleFactor)), int(math.Ceil(match.Bottom*p.scaleFactor))-top)
			drawOutline(strip, r.Inset(-stroke), stroke, color.RGBA{R: 255, A: 255})
		}
		strips = append(strips, strip)
	}
	if matchIndex == 0 {
		return nil, fmt.Errorf("text not found in capture area: %q", p.cropByText)
	}
	if len(strips) == 0 {
		return nil, fmt.Errorf("all matches excluded by ignoreindex: %q", p.cropByText)
	}
	result := strips[0]
	if len(strips) > 1 {
		result = image.NewRGBA(image.Rect(0, 0, result.Bounds().Dx(), totalHeight))
		y := 0
		for _, strip := range strips {
			if p.cropBorder {
				drawOutline(strip, strip.Bounds(), stroke, color.Black)
			}
			draw.Draw(result, strip.Bounds().Add(image.Pt(0, y)), strip, image.Point{}, draw.Src)
			y += strip.Bounds().Dy()
		}
	}
	var out bytes.Buffer
	if err := png.Encode(&out, result); err != nil {
		return nil, fmt.Errorf("encode cropped screenshot: %w", err)
	}
	return out.Bytes(), ctx.Err()
}

func drawOutline(img *image.RGBA, r image.Rectangle, width int, c color.Color) {
	width = min(width, r.Dx(), r.Dy())
	ink := image.NewUniform(c)
	for _, edge := range [...]image.Rectangle{
		image.Rect(r.Min.X, r.Min.Y, r.Max.X, r.Min.Y+width),
		image.Rect(r.Min.X, r.Max.Y-width, r.Max.X, r.Max.Y),
		image.Rect(r.Min.X, r.Min.Y, r.Min.X+width, r.Max.Y),
		image.Rect(r.Max.X-width, r.Min.Y, r.Max.X, r.Max.Y),
	} {
		draw.Draw(img, edge, ink, image.Point{}, draw.Src)
	}
}

// expandSelectElements injects JavaScript that replaces <select> elements
// matching the given CSS selector with expanded HTML dropdown overlays.
// Use "*" to expand all <select> elements on the page.
func expandSelectElements(ctx context.Context, selector string) error {
	jsSelector := selector
	if selector == "*" {
		jsSelector = "select"
	}
	js := `(function(sel) {
  var selects = document.querySelectorAll(sel);
  for (var i = 0; i < selects.length; i++) {
    var s = selects[i];
    if (s.tagName !== 'SELECT') continue;
    var rect = s.getBoundingClientRect();
    var cs = window.getComputedStyle(s);
    var selected = s.selectedIndex;

    // Create overlay container
    var overlay = document.createElement('div');
    overlay.className = '__sesnap-select-overlay';
    overlay.style.cssText = 'position:absolute;z-index:2147483647;' +
      'left:' + (rect.left + window.scrollX) + 'px;' +
      'top:' + (rect.bottom + window.scrollY) + 'px;' +
      'min-width:' + rect.width + 'px;' +
      'background:#fff;' +
      'border:1px solid #c0c0c0;' +
      'border-radius:4px;' +
      'box-shadow:0 2px 8px rgba(0,0,0,0.15);' +
      'padding:1px 0;' +
      'font-family:' + cs.fontFamily + ';' +
      'font-size:' + cs.fontSize + ';' +
      'box-sizing:border-box;' +
      'max-height:400px;overflow-y:auto;';

    for (var j = 0; j < s.options.length; j++) {
      var item = s.options[j];
      var div = document.createElement('div');
      div.textContent = item.text;
      var bgColor = j === selected ? '#0b57d0' : '#fff';
      var fgColor = j === selected ? '#fff' : '#202124';
      if (item.disabled) { fgColor = '#9e9e9e'; }
      div.style.cssText = 'padding:4px 8px;' +
        'white-space:nowrap;' +
        'cursor:default;' +
        'background:' + bgColor + ';' +
        'color:' + fgColor + ';';
      overlay.appendChild(div);
    }

    // Highlight the select element itself
    s.style.outline = '2px solid #0b57d0';
    s.style.outlineOffset = '-1px';

    document.body.appendChild(overlay);
  }
})`
	literal, _ := json.Marshal(jsSelector)
	js += "(" + string(literal) + ")"

	return chromedp.Evaluate(js, nil).Do(ctx)
}

// getElementRect returns the document rect of the first element
// matching the given CSS selector.
func getElementRect(ctx context.Context, selector string) (x, y, w, h float64, err error) {
	var rect []float64
	literal, _ := json.Marshal(selector)
	if err = chromedp.Evaluate(
		`(function(){var r=document.querySelector(`+string(literal)+`).getBoundingClientRect();return[r.x+window.scrollX,r.y+window.scrollY,r.width,r.height]})()`,
		&rect,
	).Do(ctx); err != nil {
		return
	}
	return rect[0], rect[1], rect[2], rect[3], nil
}

// addAddressBar renders a browser-style address bar with favicon and URL using
// chromedp, then stitches it on top of the page screenshot.
func addAddressBar(ctx context.Context, pageURL string, pageBuf []byte, scaleFactor float64) ([]byte, error) {
	// Get favicon as a data URI from current page (still on the target page).
	// Collects all favicon candidates from the page, tries data: URIs first
	// (no fetch needed), then attempts each URL-based candidate with fetch,
	// falling back to /favicon.ico as a last resort.
	//
	// Covered patterns:
	//   <link rel="icon" href="...">              — standard
	//   <link rel="shortcut icon" href="...">     — legacy
	//   <link rel="apple-touch-icon" href="...">  — iOS
	//   <link rel="icon" href="data:image/...">   — embedded data URI
	//   /favicon.ico                              — convention fallback
	var faviconDataURL string
	if err := chromedp.Run(ctx, chromedp.EvaluateAsDevTools(`
(async function() {
  // Collect all favicon candidates from <link> tags, then /favicon.ico
  var cs = [];
  document.querySelectorAll('link[rel*="icon"]').forEach(function(el) {
    if (el.href) cs.push(el.href);
  });
  cs.push(location.origin + '/favicon.ico');

  // Deduplicate while preserving order
  var seen = {};
  cs = cs.filter(function(u) {
    if (seen[u]) return false;
    seen[u] = true;
    return true;
  });

  // stripDarkMode removes @media (prefers-color-scheme: dark) blocks from SVG
  // to prevent favicons from rendering as white-on-white in the address bar.
  function stripDarkMode(svgText) {
    return svgText.replace(/@media\s*\(\s*prefers-color-scheme:\s*dark\s*\)\s*\{[^}]*\{[^}]*\}\s*\}/g, '');
  }

  // Try data: URIs first (instant, no fetch needed)
  for (var i = 0; i < cs.length; i++) {
    if (!cs[i].startsWith('data:')) continue;
    if (cs[i].indexOf('image/svg') !== -1) {
      try {
        var svgContent;
        if (cs[i].indexOf(';base64,') !== -1) {
          svgContent = atob(cs[i].split(';base64,')[1]);
        } else {
          svgContent = decodeURIComponent(cs[i].split(',').slice(1).join(','));
        }
        return 'data:image/svg+xml;base64,' + btoa(unescape(encodeURIComponent(stripDarkMode(svgContent))));
      } catch(e) { return cs[i]; }
    }
    return cs[i];
  }

  // Try each URL-based candidate
  // If fetch succeeds: convert to data URL (SVG: strip dark mode first)
  // If fetch fails (CORS etc.): use the URL directly in <img> tag
  for (var i = 0; i < cs.length; i++) {
    if (cs[i].startsWith('data:')) continue;
    try {
      var r = await fetch(cs[i]);
      if (!r.ok) continue;
      var b = await r.blob();
      if (b.size === 0) continue;
      if (b.type === 'image/svg+xml' || cs[i].endsWith('.svg')) {
        var svgText = await b.text();
        return 'data:image/svg+xml;base64,' + btoa(unescape(encodeURIComponent(stripDarkMode(svgText))));
      }
      var result = await new Promise(function(ok) {
        var rd = new FileReader();
        rd.onload = function() { ok(rd.result); };
        rd.onerror = rd.onabort = function() { ok(''); };
        rd.readAsDataURL(b);
      });
      if (result) return result;
    } catch (e) {
      // CORS or network error: return the URL directly for <img> tag
      return cs[i];
    }
  }
  return '';
})()`,
		&faviconDataURL,
		func(p *cdpruntime.EvaluateParams) *cdpruntime.EvaluateParams {
			return p.WithAwaitPromise(true)
		},
	)); err != nil {
		faviconDataURL = ""
	}

	// Decode page screenshot to get pixel dimensions
	pageImg, err := png.Decode(bytes.NewReader(pageBuf))
	if err != nil {
		return nil, fmt.Errorf("decode page screenshot: %w", err)
	}
	pageW := pageImg.Bounds().Dx()

	// Calculate CSS width to match the page screenshot pixel width
	cssW := int64(math.Round(float64(pageW) / scaleFactor))
	const barCSSH int64 = 52

	// Build address bar HTML and capture it in the same tab
	barHTML := buildAddressBarHTML(pageURL, faviconDataURL)
	dataURL := "data:text/html;base64," + base64.StdEncoding.EncodeToString([]byte(barHTML))

	var barBuf []byte
	if err := chromedp.Run(ctx,
		emulation.SetDeviceMetricsOverride(cssW, barCSSH, scaleFactor, false),
		chromedp.Navigate(dataURL),
		chromedp.Sleep(500*time.Millisecond),
		chromedp.ActionFunc(func(ctx context.Context) error {
			data, err := captureViewport(ctx, nil)
			if err != nil {
				return err
			}
			barBuf = data
			return nil
		}),
	); err != nil {
		return nil, fmt.Errorf("capture address bar: %w", err)
	}

	// Decode bar screenshot
	barImg, err := png.Decode(bytes.NewReader(barBuf))
	if err != nil {
		return nil, fmt.Errorf("decode bar screenshot: %w", err)
	}

	// Stitch: bar on top, page below
	barB := barImg.Bounds()
	pageB := pageImg.Bounds()
	result := image.NewRGBA(image.Rect(0, 0, pageB.Dx(), barB.Dy()+pageB.Dy()))
	draw.Draw(result, image.Rect(0, 0, barB.Dx(), barB.Dy()), barImg, barB.Min, draw.Src)
	draw.Draw(result, image.Rect(0, barB.Dy(), pageB.Dx(), barB.Dy()+pageB.Dy()), pageImg, pageB.Min, draw.Src)

	var out bytes.Buffer
	if err := png.Encode(&out, result); err != nil {
		return nil, fmt.Errorf("encode combined screenshot: %w", err)
	}
	return out.Bytes(), nil
}

// buildAddressBarHTML returns an HTML page that renders a browser-style address bar.
func buildAddressBarHTML(pageURL, faviconURL string) string {
	escapedURL := html.EscapeString(pageURL)
	imgTag := ""
	if faviconURL != "" {
		imgTag = fmt.Sprintf(`<img src="%s" width="16" height="16" style="margin-right:8px;flex-shrink:0" onerror="this.style.display='none'">`, html.EscapeString(faviconURL))
	}
	return fmt.Sprintf(`<!DOCTYPE html><html><head><style>*{margin:0;padding:0;box-sizing:border-box}`+
		`body{background:#dee1e6;display:flex;align-items:center;height:52px;padding:0 8px}`+
		`.bar{display:flex;align-items:center;flex:1;height:36px;padding:0 12px;background:#fff;border-radius:24px;`+
		`font-family:-apple-system,BlinkMacSystemFont,"Segoe UI",Roboto,Helvetica,Arial,sans-serif;font-size:14px;overflow:hidden}`+
		`.url{color:#202124;white-space:nowrap;overflow:hidden;text-overflow:ellipsis}`+
		`</style></head><body><div class="bar">%s<span class="url">%s</span></div></body></html>`, imgTag, escapedURL)
}

// clampDim clamps a CSS dimension to Chrome's max texture size to avoid tiling artifacts.
// The GPU limit is in physical pixels, so we divide by deviceScaleFactor.
func clampDim(v int64, scaleFactor float64) int64 {
	return int64(min(float64(v), math.Floor(float64(maxPhysicalDim)/scaleFactor)))
}

func logSettings(profileDir string) {
	for i, u := range urls {
		log.Printf("         url[%d]: %s", i, u)
	}
	log.Printf("          query: %s", *arguments.querySelector)
	log.Printf("         output: %s", *arguments.outputPath)
	log.Printf("    profile dir: %s", profileDir)
	log.Printf("       viewport: %dx%d", *arguments.windowWidth, *arguments.windowHeight)
	log.Printf("          hover: %s", *arguments.hoverSelector)
	log.Printf("         clicks: %v", clickSelectors)
	log.Printf("  expand-select: %s", *arguments.expandSelect)
	log.Printf("   scale factor: %.1f", deviceScaleFactor)
	log.Printf("full screenshot: %v", *arguments.fullScreenshot)
	log.Printf("       headless: %v", !*arguments.noHeadless)
	log.Printf("       parallel: %d", *arguments.parallel)
	log.Printf("   wait seconds: %d", *arguments.waitSeconds)
	for i, cf := range chromeFlags {
		log.Printf("  chrome flag[%d]: %s", i, cf)
	}
}

// =======================================
// flag Utils
// =======================================

// defineFlagSlice registers a stringSlice flag with both short and long names.
func defineFlagSlice(short, long, description string, s *stringSlice) {
	flagUsage := short + UsageDummy + description
	flag.Var(s, long, flagUsage)
	flag.Var(s, short, UsageDummy)
}

// Helper function for flag
func defineFlagValue[T comparable](short, long string, defaultValue T, description string, flagFunc func(name string, value T, usage string) *T, flagVarFunc func(p *T, name string, value T, usage string)) *T {
	flagUsage := short + UsageDummy + description
	var zero T
	if defaultValue != zero {
		flagUsage = flagUsage + fmt.Sprintf(" (default %v)", defaultValue)
	}
	f := flagFunc(long, defaultValue, flagUsage)
	flagVarFunc(f, short, defaultValue, UsageDummy)
	return f
}

// Custom usage message
func customUsage(description string) func() {
	return func() {
		optionsUsage, requiredOptionExample := getOptionsUsage()
		fmt.Fprintf(flag.CommandLine.Output(), "sesnap %s\n\n", version)
		fmt.Fprintf(flag.CommandLine.Output(), "Usage: %s %s[OPTIONS]\n\n", func() string { e, _ := os.Executable(); return filepath.Base(e) }(), requiredOptionExample)
		fmt.Fprintf(flag.CommandLine.Output(), "Description:\n  %s\n\n", description)
		fmt.Fprintf(flag.CommandLine.Output(), "Options:\n%s", optionsUsage)
	}
}

// Get options usage message
func getOptionsUsage() (string, string) {
	requiredOptionExample := ""
	optionNameWidth := 0
	usages := make([]string, 0)
	flag.VisitAll(func(f *flag.Flag) {
		name, _ := flag.UnquoteUsage(f)
		optionNameWidth = max(optionNameWidth, len(f.Name)+len(name)+5)
	})
	flag.VisitAll(func(f *flag.Flag) {
		if f.Usage == UsageDummy {
			return
		}
		value, _ := flag.UnquoteUsage(f)
		short, mainUsage, _ := strings.Cut(f.Usage, UsageDummy)
		if strings.Contains(mainUsage, Req) {
			requiredOptionExample += fmt.Sprintf("--%s %s ", f.Name, value)
		}
		usages = append(usages, fmt.Sprintf("  -%-1s, --%-"+strconv.Itoa(optionNameWidth)+"s %s\n", short, f.Name+" "+value, mainUsage))
	})
	sort.SliceStable(usages, func(i, j int) bool {
		return strings.Count(usages[i], Req) > strings.Count(usages[j], Req)
	})
	return strings.Join(usages, ""), requiredOptionExample
}

// =======================================
// MCP Server
// =======================================

func runMCPServer(ctx, browserCtx context.Context, sem chan struct{}) error {
	s := server.NewMCPServer(
		"sesnap",
		version,
		server.WithToolCapabilities(false),
	)

	// Shared inputs keep both screenshot tools consistent.
	options := []mcp.ToolOption{
		mcp.WithArray("urls",
			mcp.Description("URLs to capture"),
			mcp.WithStringItems(),
			mcp.Required(),
			mcp.MinItems(1),
		),
		mcp.WithNumber("width", mcp.Description("Viewport width in CSS pixels (default: 1280)")),
		mcp.WithNumber("height", mcp.Description("Viewport height in CSS pixels (default: 860)")),
		mcp.WithBoolean("full", mcp.Description("Enable full-page screenshot (default: false)")),
		mcp.WithString("query", mcp.Description("CSS selector to screenshot a specific element")),
		mcp.WithNumber("wait", mcp.Description("Wait seconds after navigation before capture (default: 3)")),
		mcp.WithString("click", mcp.Description("Click the first element matching this CSS selector before capture")),
		mcp.WithArray("clicks", mcp.Description("CSS selectors to click in order before capture; cannot be combined with click"), mcp.WithStringItems()),
		mcp.WithString("wait_for", mcp.Description("Wait for the first element matching this CSS selector to become visible after clicks, before capture")),
		mcp.WithString("hover", mcp.Description("Hover over the first element matching this CSS selector before capture")),
		mcp.WithString("expand_select", mcp.Description("Expand <select> elements as HTML overlay. Use CSS selector or \"*\" for all")),
		mcp.WithBoolean("address_bar", mcp.Description("Add browser-style address bar to screenshot (default: false)")),
		mcp.WithString("crop_by_text", mcp.Description("Find rendered HTML text and stack a crop for each match")),
		mcp.WithString("crop_options", mcp.Description(cropOptionHelp)),
		mcp.WithString("format", mcp.Description("Image format: \"png\" or \"jpeg\" (default: \"png\")")),
		mcp.WithNumber("quality", mcp.Description("JPEG quality 1-100 (default: 80, only used with format=jpeg)")),
		mcp.WithNumber("scale", mcp.Description("Device scale factor (default: 1.0)")),
		mcp.WithNumber("timeout", mcp.Description("Timeout seconds per URL (default: 60)")),
		mcp.WithBoolean("sequential_per_domain", mcp.Description("Capture URLs with the same hostname sequentially in input order within this request; different hostnames remain parallel (default: false)")),
	}
	s.AddTool(mcp.NewTool("screenshot", append(options, mcp.WithDescription("Take screenshots of web pages and return images directly."))...), mcpScreenshotHandler(browserCtx, sem, false))

	// screenshot_to_file: capture URLs and save to files (no image tokens)
	s.AddTool(
		mcp.NewTool("screenshot_to_file", append(options,
			mcp.WithDescription("Take screenshots of web pages and save to files. Returns file paths instead of images."),
			mcp.WithString("output", mcp.Description("Output file path (auto-numbered for multiple URLs: <base>_001.png, _002.png, ...)"), mcp.Required()),
		)...),
		mcpScreenshotHandler(browserCtx, sem, true),
	)

	// --- 6. Start stdio server ---
	return server.NewStdioServer(s).Listen(ctx, os.Stdin, os.Stdout)
}

// mcpCaptureParams builds captureParams from MCP tool request arguments.
func mcpCaptureParams(request mcp.CallToolRequest) (captureParams, error) {
	args := request.GetArguments()
	if _, ok := args["crop_height"]; ok {
		return captureParams{}, fmt.Errorf("crop_height was replaced by crop_options; use height=<pixels>")
	}
	values := map[string]float64{}
	for _, spec := range []struct {
		key                string
		fallback, min, max float64
	}{
		{"width", float64(defaultWidth), 1, float64(maxPhysicalDim)},
		{"height", float64(defaultHeight), 1, float64(maxPhysicalDim)},
		{"wait", defaultWait, 0, float64(maxWaitSeconds)},
		{"timeout", captureTimeout.Seconds(), 1, float64(maxWaitSeconds)},
		{"quality", defaultQuality, 1, 100},
		{"scale", 1, 0, float64(maxPhysicalDim)},
	} {
		value := spec.fallback
		if raw, ok := args[spec.key]; ok {
			switch v := raw.(type) {
			case float64:
				value = v
			case int:
				value = float64(v)
			default:
				return captureParams{}, fmt.Errorf("%s must be a number", spec.key)
			}
		}
		if math.IsNaN(value) || math.IsInf(value, 0) || value < spec.min || value > spec.max ||
			(spec.key != "scale" && math.Trunc(value) != value) {
			return captureParams{}, fmt.Errorf("%s is out of range or not an integer", spec.key)
		}
		values[spec.key] = value
	}
	for _, key := range []string{"query", "click", "wait_for", "hover", "expand_select", "format", "output", "crop_by_text", "crop_options"} {
		if raw, ok := args[key]; ok {
			if _, ok := raw.(string); !ok {
				return captureParams{}, fmt.Errorf("%s must be a string", key)
			}
		}
	}
	for _, key := range []string{"full", "address_bar", "sequential_per_domain"} {
		if raw, ok := args[key]; ok {
			if _, ok := raw.(bool); !ok {
				return captureParams{}, fmt.Errorf("%s must be a boolean", key)
			}
		}
	}
	_, hasClick := args["click"]
	_, hasClicks := args["clicks"]
	if hasClick && hasClicks {
		return captureParams{}, fmt.Errorf("click and clicks cannot be specified together")
	}

	var selectors []string
	if hasClicks {
		var err error
		selectors, err = request.RequireStringSlice("clicks")
		if err != nil {
			return captureParams{}, err
		}
	} else if hasClick {
		sel, err := request.RequireString("click")
		if err != nil {
			return captureParams{}, err
		}
		if sel != "" {
			selectors = []string{sel}
		}
	}

	p := captureParams{
		windowWidth:         int64(values["width"]),
		windowHeight:        int64(values["height"]),
		waitSeconds:         int(values["wait"]),
		querySelector:       request.GetString("query", ""),
		clickSelectors:      selectors,
		waitSelector:        request.GetString("wait_for", ""),
		hoverSelector:       request.GetString("hover", ""),
		expandSelect:        request.GetString("expand_select", ""),
		fullScreenshot:      request.GetBool("full", false),
		showAddressBar:      request.GetBool("address_bar", false),
		scaleFactor:         values["scale"],
		timeout:             time.Duration(values["timeout"]) * time.Second,
		sequentialPerDomain: request.GetBool("sequential_per_domain", false),
		cropByText:          request.GetString("crop_by_text", ""),
	}
	if err := p.parseCropOption(request.GetString("crop_options", "")); err != nil {
		return captureParams{}, err
	}
	return p, p.validate()
}

// mcpScreenshotHandler returns a tool handler that captures screenshots.
// If toFile is true, screenshots are saved to disk; otherwise returned as base64 images.
func mcpScreenshotHandler(browserCtx context.Context, sem chan struct{}, toFile bool) server.ToolHandlerFunc {
	return func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		reqURLs, err := request.RequireStringSlice("urls")
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		if len(reqURLs) == 0 {
			return mcp.NewToolResultError("urls must not be empty"), nil
		}
		for _, url := range reqURLs {
			if strings.TrimSpace(url) == "" {
				return mcp.NewToolResultError("URLs must not be empty"), nil
			}
		}

		p, err := mcpCaptureParams(request)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		format := request.GetString("format", "png")
		quality := int(request.GetFloat("quality", defaultQuality))
		if format != "png" && format != "jpeg" {
			return mcp.NewToolResultError("format must be png or jpeg"), nil
		}

		var outputBase string
		if toFile {
			outputBase, err = request.RequireString("output")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			if strings.TrimSpace(outputBase) == "" {
				return mcp.NewToolResultError("output must not be empty"), nil
			}
		}

		type captureResult struct {
			index int
			buf   []byte
			err   error
		}
		results := make(chan captureResult, len(reqURLs))

		for _, group := range p.urlGroups(reqURLs) {
			go func() {
				for _, i := range group {
					buf, captureErr := captureTab(ctx, browserCtx, sem, reqURLs[i], p)
					results <- captureResult{i, buf, captureErr}
				}
			}()
		}

		// Collect results in order
		ordered := make([]captureResult, len(reqURLs))
		for range reqURLs {
			r := <-results
			ordered[r.index] = r
		}

		// Build response
		var content []mcp.Content
		failed := false
		for i, r := range ordered {
			if r.err != nil {
				failed = true
				content = append(content, mcp.TextContent{
					Type: "text",
					Text: fmt.Sprintf("[%d] %s: error: %v", i+1, reqURLs[i], r.err),
				})
				continue
			}

			imgBuf := r.buf
			mimeType := "image/png"
			if format == "jpeg" {
				mimeType = "image/jpeg"
				imgBuf, err = convertToJPEG(r.buf, quality)
				if err != nil {
					failed = true
					content = append(content, mcp.TextContent{
						Type: "text",
						Text: fmt.Sprintf("[%d] %s: JPEG conversion error: %v", i+1, reqURLs[i], err),
					})
					continue
				}
			}

			if toFile {
				outPath := mcpOutputPath(outputBase, i, len(reqURLs), format)
				if err := saveImage(outPath, imgBuf); err != nil {
					failed = true
					content = append(content, mcp.TextContent{
						Type: "text",
						Text: fmt.Sprintf("[%d] %s: write error: %v", i+1, reqURLs[i], err),
					})
					continue
				}
				content = append(content, mcp.TextContent{
					Type: "text",
					Text: fmt.Sprintf("[%d] %s -> %s", i+1, reqURLs[i], outPath),
				})
			} else {
				encoded := base64.StdEncoding.EncodeToString(imgBuf)
				content = append(content, mcp.TextContent{
					Type: "text",
					Text: fmt.Sprintf("[%d] %s", i+1, reqURLs[i]),
				})
				content = append(content, mcp.ImageContent{
					Type:     "image",
					Data:     encoded,
					MIMEType: mimeType,
				})
			}
		}

		return &mcp.CallToolResult{Content: content, IsError: failed}, nil
	}
}

// mcpOutputPath returns the output file path for the i-th URL in MCP mode.
func mcpOutputPath(base string, index, total int, format string) string {
	ext := "." + format
	dir := filepath.Dir(base)
	name := filepath.Base(base)
	nameNoExt := strings.TrimSuffix(name, filepath.Ext(name))

	if total == 1 {
		// Ensure correct extension
		return filepath.Join(dir, nameNoExt+ext)
	}
	return filepath.Join(dir, fmt.Sprintf("%s_%03d%s", nameNoExt, index+1, ext))
}

// convertToJPEG converts PNG image bytes to JPEG with the given quality.
func convertToJPEG(pngBuf []byte, quality int) ([]byte, error) {
	img, err := png.Decode(bytes.NewReader(pngBuf))
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: quality}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
