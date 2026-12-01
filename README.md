# sesnap

A CLI and MCP screenshot tool powered by [chromedp](https://github.com/chromedp/chromedp). Only Chrome is required at runtime.

- Capture multiple URLs in parallel within one Chrome process.
- Log in manually before capture and reuse a dedicated Chrome profile.
- Capture viewports, full pages, or elements, with optional interactions and a browser-style address bar.

<img width="50%" height="50%" alt="Browser-style address bar sample" src="https://github.com/user-attachments/assets/b05a3711-92b4-4e00-bfca-e96cca693d67"/>

## Requirements

- Google Chrome / Chromium installed

**For development:**
- Go 1.26+

## Installation

### Homebrew

```bash
brew install xshoji/tap/sesnap --cask
```


### Build from source

```bash
git clone https://github.com/xshoji/sesnap.git
cd sesnap
go build -ldflags="-s -w" -trimpath -o sesnap .
```

Set `SESNAP_CHROME_PATH` to use a specific Chrome executable.

## Usage

```bash
sesnap -u <URL> -o /tmp/screenshot.png [options]
```

### Options

| Short | Long | Default | Description |
|-------|------|---------|-------------|
| `-u` | `--url` | *(required)* | URL to capture (can be specified multiple times) |
| `-o` | `--output` | *(required)* | Output file path (auto-numbered with multiple URLs: `_001.png`, `_002.png`, …) |
| `-q` | `--query` | `""` | CSS selector – screenshot the first matching element |
| `-p` | `--profile` | `""` | Dedicated Chrome user-data directory; created if missing and reused on later runs |
| `-l` | `--login` | — | Open a login URL in visible Chrome; repeat for multiple URLs. Optional `URL;javascript:CODE` runs when the page opens |
| `-w` | `--wait` | `3` | Wait seconds after navigation before capturing |
| `-W` | `--width` | `1280` | Viewport width |
| `-H` | `--height` | `860` | Viewport height |
| `-e` | `--hover` | `""` | Hover over the first element matching the CSS selector before capture |
| `-c` | `--click` | — | Click the first element matching the CSS selector before capture; repeat to click in order |
| `-a` | `--wait-for` | `""` | Wait for the first element matching this CSS selector to become visible after clicks, before hover and capture |
| `-s` | `--expand-select` | `""` | Expand `<select>` elements as HTML dropdown overlay before capture. Use CSS selector or `"*"` for all |
| `-f` | `--full` | `false` | Enable full-page screenshot |
| `-b` | `--address-bar` | `false` | Add browser-style address bar (favicon + actual browser URL at capture time) to the top of screenshot |
| `-T` | `--crop-by-text` | — | Find rendered HTML text and stack a crop for each match |
| `-O` | `--crop-options` | — | Semicolon-separated crop options, e.g. `height=200;border=1;highlight=1` |
| `-d` | `--debug` | `false` | Enable debug mode |
| `-n` | `--no-headless` | `false` | Show the capture browser window; login is always visible |
| `-j` | `--parallel` | `NumCPU` | Max number of parallel tabs for screenshot capture |
| `-S` | `--sequential-per-domain` | `false` | Capture URLs with the same hostname sequentially in input order; different hostnames remain parallel |
| `-t` | `--timeout` | `60` | Timeout seconds per URL, including navigation and interactions |
| `-m` | `--mcp` | `false` | Run as MCP (Model Context Protocol) server over stdio |
| `-C` | `--chrome-flag` | `""` | Extra Chrome flag as `key=value` (can be specified multiple times) |

### Examples

```bash
# Viewport screenshot
sesnap -u="https://www.example.com/" -W=1280 -H=800 -o=/tmp/example.png

# Element screenshot with CSS selector
sesnap -u="https://news.yahoo.co.jp/" -q="#liveStream" -o="/tmp/livestream.png"

# Full-page screenshot
sesnap -u="https://www.example.com/" -f -o=/tmp/fullpage.png

# Multiple URLs (parallel capture)
sesnap -u="https://www.yahoo.co.jp/" -u="https://www.google.com/" -o=/tmp/sites.png

# Serialize each hostname to avoid concurrent login redirects
sesnap -S -j=4 -u="https://example.com/dashboard" \
  -u="https://other.example.org/" -u="https://example.com/settings" -o=/tmp/sites.png

# Log in on both tabs, then press Enter in the terminal to capture
sesnap -p "$HOME/.sesnap/work" \
  -l https://example.com/login -l https://other.example.org/login \
  -u https://example.com/dashboard -u https://other.example.org/settings \
  -o /tmp/dashboard.png

# Later: omit -l to capture headlessly with the saved session
sesnap -p "$HOME/.sesnap/work" -u https://example.com/dashboard -o /tmp/dashboard.png

# Custom Chrome flags
sesnap -u="https://example.com/" -C="lang=ja" -C="disable-extensions" -o=/tmp/example.png

# Click in order, wait for a submenu, then hover and capture with an address bar
sesnap -u="https://example.com/" -c=".menu-button" -c=".category" \
  -a="#submenu" -e=".submenu-item" -b -o=/tmp/submenu.png

# Expand a <select> dropdown (use -s="*" to expand all)
sesnap -u="https://example.com/" -s="select#country" -o=/tmp/select.png
```

After navigation, actions run in this order: clicks → wait-for → hover → select expansion → capture.

- Repeat `-c` to click in order. Each click waits for visibility, then at least 500ms and any detected navigation. Capture stays in the original tab; new tabs are not followed.
- For asynchronous updates, use `-a` / `--wait-for` with a selector specific to the desired state. It waits for visibility without cropping. `-w` applies only after initial navigation.
- Each URL has a 60-second deadline (`-t` / `--timeout`), starting when a capture slot is acquired; initial navigation has a separate 10-second limit. A failed URL does not stop other URLs, but any failure returns a nonzero exit status.
- `-S` / `--sequential-per-domain` groups input URLs by hostname (case-insensitive, ignoring a trailing dot, scheme, and port). Subdomains are separate groups. Within each group, the next tab opens only after the previous capture finishes and its tab closes, even after a failure. Different groups share the `-j` limit; output numbering still follows input order. Grouping uses the input URL, not redirect destinations, so different hosts sharing an identity provider can still overlap during login.

### Crop by text

```bash
sesnap -u 'https://example.com/report' -b --crop-by-text '合計金額' \
  --crop-options 'height=200;border=1;highlight=1' -o total.png
```

`--crop-options` requires `--crop-by-text`. Use any of these options, separated by semicolons:

- `height`: Height per match in CSS pixels. `0` (default) keeps up to 180 CSS pixels above and below the match.
- `border`: `1` draws a black border around each crop when multiple crops remain; `0` (default) disables it.
- `highlight`: `1` draws a red outline around the matched text, even for a single match; `0` (default) disables it.
- `ignoreindex`: Comma-separated match numbers to skip, e.g. `ignoreindex=1,2,3`. Numbering starts at 1 in search order for each URL, before any exclusions. Numbers beyond the last match are ignored. This skips crops; it does not redact text visible in other crops.

Chrome searches rendered text in the main document, case-sensitively and without regular expressions. No extra tools or language data are needed. Text drawn in images or canvases is not searchable.

In viewport mode sesnap scrolls to matches, including ones below the fold. With `-f` or `-q`, matches are limited to the full-page capture area or the selected element, respectively. Each match retains the capture area's full width. A positive height centers the crop on the match, shifting it inward at the edges where necessary. The crops are stacked in search order into one image per URL. With `-b`, the address bar is added once at the top; it is not searched or counted in the crop height.

If no text matches or all matches are skipped, no image is written for that URL and a capture error is returned. Other URLs still run.

### MCP Server Mode

Run `sesnap --mcp` as an [MCP](https://modelcontextprotocol.io) server over stdio. Chrome stays running across requests. Client configuration (e.g. `claude_desktop_config.json`):

```json
{
  "mcpServers": {
    "sesnap": {
      "command": "sesnap",
      "args": ["--mcp", "-j", "4"]
    }
  }
}
```

| Tool | Description |
|------|-------------|
| `screenshot` | Return base64 images (PNG by default; supports `format: "jpeg"`) |
| `screenshot_to_file` | Save images and return file paths |

Screenshot request example:

```json
{"urls": ["https://example.com/"], "clicks": [".menu-button", ".menu-item"], "wait_for": "#ready", "address_bar": true}
```

`urls` is required and must be nonempty; `screenshot_to_file` also requires `output`. Use either `clicks` or the legacy single `click`, never both. `wait_for` waits for visibility without cropping; `address_bar` shows the URL at capture time.

Each URL uses a separate tab. `timeout` defaults to 60 seconds; cancellation stops active and queued captures. Any capture or file-write failure sets `isError: true`, while successful results remain in the response.

Set `"sequential_per_domain": true` on either screenshot tool to enable the same hostname grouping within that request (default: `false`). Separate MCP requests are not grouped together.

Both screenshot tools accept `crop_by_text` and `crop_options` with the same semantics as the CLI flags. Set `address_bar: true` to keep the bar above the crops.

### Chrome Profiles

`-p` now uses a dedicated [Chrome user-data directory](https://chromium.googlesource.com/chromium/src/+/HEAD/docs/user_data_dir.md) directly. Choose a new or empty directory; sesnap initializes it and reuses it on later runs. Do not pass your everyday Chrome profile or an old cache. `-r` and `SESNAP_CACHE_DIR` are no longer used. Without `-p`, Chrome uses a temporary profile.

`-l` opens each login URL in its own tab in visible Chrome. Finish signing in on all tabs, then press Enter after the prompt. You can close the Chrome window before pressing Enter. `-l` requires a terminal and discards input queued before the prompt. sesnap does not detect login success.

Append `;javascript:CODE` to fill or submit a login form before the Enter prompt. sesnap waits for page load and two animation frames. For a form rendered later, add `;wait-for:CSS` before `;javascript:` to wait for a visible element. Readiness and any returned Promise share the `-t` timeout. A script runs only on the origin named in its `-l` URL; to automate an external identity provider, specify its login URL directly. Only run trusted scripts and keep real passwords off the command line.

```bash
sesnap -p "$HOME/.sesnap/work" \
  -l 'https://example.com/login;wait-for:#sign-in;javascript:document.querySelector("#sign-in").click()' \
  -u https://example.com/dashboard -o /tmp/dashboard.png
```

After Enter, sesnap shuts down login Chrome and starts capture Chrome with the same profile. Capture runs headlessly unless you pass `-n`. Without `-p`, the temporary profile is shared only within this run. Cookies can carry over; tab-local `sessionStorage` does not. `-l` is CLI-only; for MCP, log in first with the CLI and then start the server with the same `-p`. Remove old `-r` arguments and `list_profiles` calls from MCP clients.

Use a private directory owned by your user (`0700` on macOS/Linux). Only one sesnap process may use it at a time. After forced termination, remove its `.sesnap.lock` directory only after confirming sesnap and Chrome have exited. Never delete Chrome's `Singleton*` locks.

### Limitations

- **Full-page screenshot size limit** — Full-page (`-f`) and element (`-q`) screenshots are limited by Chrome's GPU texture size of 16384 physical pixels per axis. With the default scale factor (2.0), this means pages taller or wider than **8192 CSS pixels** will be clipped. At scale factor 1.0, the limit is 16384 CSS pixels.
- **Element position limit** — Element capture resets scrolling and clips to the expanded viewport. Elements outside its maximum bounds produce an error rather than an image of another region.

### Tips

- **Icon fonts showing as ✕ marks** — Web fonts (e.g., Font Awesome, Material Icons) may not finish loading within the default wait time. Try increasing `-w` (e.g., `-w 10`).

## Development

### Build

For a local build, see [Build from source](#build-from-source). To cross-compile with GoReleaser:

```bash
goreleaser build --snapshot --clean
```

### Test

```bash
# Unit tests only (no Chrome required)
go test -v

# All tests including E2E (Chrome required)
SESNAP_E2E=1 go test -v
```

## Release

Pushing a version tag runs the `release` workflow: it tests, builds, publishes
the GitHub release, and updates the Homebrew cask.

```bash
# Release
v=v0.4.1; git tag "${v}" && git push origin "refs/tags/${v}"

# Move the tag to HEAD and re-run the release
v=v0.4.1; git tag -f "${v}" && git push -f origin "refs/tags/${v}"
```

Deleting a tag turns its release into a draft. Move the tag instead to keep the
release and its existing notes while replacing its assets. Checksums change;
fix an already published version with a new version instead.

## License

See [LICENSE](LICENSE) for details.
