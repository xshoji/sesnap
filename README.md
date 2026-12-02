# sesnap

Capture web pages from the command line or an MCP client. sesnap uses one Chrome process to capture multiple URLs in parallel, with a separate tab for each URL. Capture a viewport, a full page, or an element, and use a dedicated Chrome profile for sites that require sign-in.

<img width="50%" height="50%" alt="Browser-style address bar sample" src="https://github.com/user-attachments/assets/b05a3711-92b4-4e00-bfca-e96cca693d67"/>

## Installation

Install Google Chrome or Chromium. sesnap uses [chromedp](https://github.com/chromedp/chromedp) and does not need Go, Node.js, or a WebDriver at runtime. If Chrome is not found automatically, set `SESNAP_CHROME_PATH` to the executable path.

### Homebrew (macOS)

```bash
brew install xshoji/tap/sesnap --cask
```

### Release archives

Download the archive for your OS and architecture from [GitHub Releases](https://github.com/xshoji/sesnap/releases). Extract it and put `sesnap` (or `sesnap.exe` on Windows) on your `PATH`. Archives are available for macOS, Linux, and Windows on x86-64 and ARM64.

### Build from source

Requires Go 1.26.1 or newer.

```bash
git clone https://github.com/xshoji/sesnap.git
cd sesnap
go build -ldflags="-s -w" -trimpath -o sesnap .
```

## Quick start

```bash
sesnap -u https://example.com/ -o example.png
```

This saves a PNG of a 1280 × 860 CSS pixel viewport. Chrome runs headlessly by default. Add `-f` for a full page, or `-q 'main'` to capture the first matching element (`-f` takes precedence if both are set). Add `-b` to show the final URL above the image.

```bash
sesnap -u https://example.com/ -u https://example.org/ -o sites.png
```

The output names follow URL order: `sites_001.png` for `example.com`, `sites_002.png` for `example.org`. For signed-in pages, see [Sign in and reuse a profile](#sign-in-and-reuse-a-profile).

## CLI options

| Short | Long | Default | Description |
|-------|------|---------|-------------|
| `-u` | `--url` | *(required for CLI capture)* | URL to capture; repeat for multiple URLs |
| `-o` | `--output` | *(required for CLI capture)* | PNG output path. For multiple URLs, replace the extension with `_001.png`, `_002.png`, etc. |
| `-q` | `--query` | `""` | Capture the first element matching this CSS selector |
| `-p` | `--profile` | `""` | Dedicated Chrome user-data directory; created if missing and reused on later runs |
| `-l` | `--login` | — | Open a login URL in visible Chrome; repeat for multiple URLs. Use `URL[;domain:HOST];javascript:CODE` to run a script |
| `-w` | `--wait` | `3` | Wait seconds after navigation before capturing |
| `-W` | `--width` | `1280` | Viewport width in CSS pixels |
| `-H` | `--height` | `860` | Viewport height in CSS pixels |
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
| `-C` | `--chrome-flag` | — | Extra Chrome flag as `key` or `key=value`, without the leading `--`; repeat for multiple flags |

## Capture recipes

```bash
# Capture an element at 1× scale
sesnap -u https://example.com/ -q h1 -C device-scale-factor=1.0 -o title.png

# Serialize each hostname to avoid concurrent login redirects
sesnap -S -j=4 -u="https://example.com/dashboard" \
  -u="https://other.example.org/" -u="https://example.com/settings" -o=/tmp/sites.png

# Custom Chrome flags
sesnap -u="https://example.com/" -C="lang=ja" -C="disable-extensions" -o=/tmp/example.png

# Click in order, wait for a submenu, then hover and capture with an address bar
sesnap -u="https://example.com/" -c=".menu-button" -c=".category" \
  -a="#submenu" -e=".submenu-item" -b -o=/tmp/submenu.png

# Expand a <select> dropdown (use -s="*" to expand all)
sesnap -u="https://example.com/" -s="select#country" -o=/tmp/select.png
```

After initial navigation, sesnap applies the `-w` delay, then clicks, waits for `-a`, hovers, expands selects, and captures the image. Omitted actions are skipped.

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

## MCP server

Run `sesnap --mcp` as an [MCP](https://modelcontextprotocol.io) server over stdio. Chrome stays running across requests. Client configuration (e.g. `claude_desktop_config.json`):

```json
{
  "mcpServers": {
    "sesnap": {
      "command": "/absolute/path/to/sesnap",
      "args": ["--mcp", "-j", "4"]
    }
  }
}
```

| Tool | Description |
|------|-------------|
| `screenshot` | Return base64-encoded images |
| `screenshot_to_file` | Write images on the server's machine and return their file paths |

Screenshot request example:

```json
{"urls": ["https://example.com/"], "clicks": [".menu-button", ".menu-item"], "wait_for": "#ready", "address_bar": true}
```

Both tools require a nonempty `urls` array and accept these options:

| Parameters | Behavior |
|------------|----------|
| `width`, `height`, `scale` | Viewport in CSS pixels (1280 × 860 by default); device scale defaults to `1.0` in MCP and `2.0` in the CLI |
| `full`, `query` | Full-page or element capture; viewport by default |
| `wait`, `clicks`, `wait_for`, `hover`, `expand_select` | Same action order as the CLI. `wait` defaults to 3 seconds. Use `clicks` or the legacy single `click`, never both |
| `address_bar`, `crop_by_text`, `crop_options` | Same behavior as the CLI; the bar appears above the crops |
| `format`, `quality` | `png` (default) or `jpeg`; JPEG quality is 1–100 (default: 80) |
| `timeout`, `sequential_per_domain` | Per-URL timeout in seconds (default: 60); hostname grouping is off by default and applies only within a request |

`screenshot_to_file` also requires `output`. The server sets the extension from `format` and adds `_001`, `_002`, etc. for multiple URLs. For example, `"output": "shot.png", "format": "jpeg"` produces `shot_001.jpeg` and `shot_002.jpeg` for two URLs.

Results follow URL order. If any capture or file write fails, the tool sets `isError: true` and still returns successful results. Cancellation stops active and queued captures.

To capture signed-in pages, sign in with the CLI first and then add `--profile` and the same absolute profile path to the server's `args`. Stop the CLI run before starting the server.

## Sign in and reuse a profile

Use `-p` with a new or empty directory to save the session across runs. sesnap uses this dedicated [Chrome user-data directory](https://chromium.googlesource.com/chromium/src/+/HEAD/docs/user_data_dir.md) directly. Do not point it at your everyday Chrome profile or an old sesnap cache.

```bash
# Sign in on both tabs, then press Enter at the terminal prompt.
sesnap -p "$HOME/.sesnap/work" \
  -l https://example.com/login -l https://other.example.org/login \
  -u https://example.com/dashboard -u https://other.example.org/settings \
  -o dashboard.png

# Later, reuse the profile and omit -l.
sesnap -p "$HOME/.sesnap/work" -u https://example.com/dashboard -o dashboard.png
```

`-l` opens each login URL in its own visible tab. Wait for sign-in to finish before pressing Enter; sesnap does not detect login success. You can close the window first. `-l` requires an interactive terminal and discards input queued before the prompt.

After Enter, sesnap closes login Chrome if it is still running, then starts capture Chrome with the same profile. Capture is headless unless you pass `-n`. With `-l` but without `-p`, the processes share a temporary profile for this run only. New login profiles start with Chrome session restore enabled; sesnap does not overwrite existing preferences. Cookies can carry over, but tab-local `sessionStorage` does not.

### Run a script before sign-in confirmation

Append `;javascript:CODE` to fill or submit a login form before the Enter prompt. sesnap waits for page load and two animation frames. Readiness and any returned Promise share the `-t` timeout.

By default, the script runs only on the origin of the `-l` URL. If that URL redirects to an external identity provider, add `;domain:HOST` immediately after the URL. The script then runs only on HTTP(S) pages whose hostname exactly matches `HOST`, regardless of port. Use a hostname without a scheme, port, or wildcard. Only run trusted scripts and keep real passwords off the command line.

```bash
sesnap -p "$HOME/.sesnap/work" \
  -l 'https://example.com/login;domain:login.example.net;javascript:document.querySelector("#sign-in").click()' \
  -u https://example.com/dashboard -o /tmp/dashboard.png
```

### Profile ownership and locks

Use a private directory owned by your user (`0700` on macOS/Linux). Only one sesnap process may use it at a time. After forced termination, remove its `.sesnap.lock` directory only after confirming sesnap and Chrome have exited. Never delete Chrome's `Singleton*` locks.

When upgrading from a version that used copied profiles, remove `-r`, `SESNAP_CACHE_DIR`, and any MCP `list_profiles` calls. Sign in again using a new dedicated directory.

## Limits and troubleshooting

- **Image size:** The capture viewport is limited to 16,384 physical pixels per axis. Full-page and element capture can clip content at this limit. At the CLI default of `2.0`, that is 8,192 CSS pixels; at the MCP default of `1.0`, it is 16,384 CSS pixels. Use `-C device-scale-factor=1.0` in the CLI or `scale` in MCP to change it.
- **Element out of bounds:** Element capture resets scrolling and clips to the expanded viewport. An element that starts outside the capturable area produces an error.
- **Missing icon fonts:** If web fonts have not loaded, icons may appear as placeholders. Try increasing `-w` (for example, `-w 10`) or MCP `wait`.

## Development

### Build

For a local build, see [Build from source](#build-from-source). To cross-compile with GoReleaser:

```bash
goreleaser build --snapshot --clean
```

### Test

```bash
# Unit tests only (no Chrome required)
go test -v ./...

# All tests including E2E (Chrome required)
SESNAP_E2E=1 go test -v ./...

# Linux without a display
SESNAP_E2E=1 xvfb-run -a go test -v ./...
```

## Release

Pushing a new `vX.Y.Z` tag runs the [release workflow](.github/workflows/release.yml). It runs the tests, publishes the archives to GitHub Releases, and updates the Homebrew cask.

```bash
version=vX.Y.Z # Replace with the next version number.
git tag "$version" && git push origin "refs/tags/$version"
```

Publish a new version to correct an existing release. Replacing assets under a published tag changes their checksums.

## License

See [LICENSE](LICENSE) for details.
