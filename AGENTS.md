# AGENT.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Project Overview

Synapse is a personal thought aggregation platform that collects content from multiple sources (X.com, Bilibili, QZone) via a Chrome extension, pushes it to a local Synapse server, and stores it as Markdown with YAML front matter.

> **动静分离（2026-11）**：内容数据 + 展示站点已拆分到独立项目 **`apps/extension/2601-synapse-content`**（内含 `social-media-data/` 与 `website/`）。本仓库只负责采集与写入（采集器 + 本地服务）。站点构建、数据同步请见该项目仓库。

### Architecture

本仓库保留两个组件（采集/写入侧，即「静」的部分）：

1. **Chrome Extension** (`/chrome-extension`) - Content collectors for X.com, Bilibili, and QZone
2. **Local Server** (`/server`) - Go HTTP server that receives collected content and writes Markdown files

展示与数据（「动」的部分）位于独立项目：
3. **Website + Data**（独立仓库 `apps/extension/2601-synapse-content`）- `social-media-data/` 动态内容 + Astro 静态站点

### Data Flow

Content flows through the system as:
- User triggers collection via Chrome extension on X/Bilibili/QZone pages
- Extension parses page DOM to extract content, metadata, and images
- Extension sends content to the local server with bearer-token auth
- Images are sent as base64 when possible; remote URLs are kept as fallback
- Local server saves Markdown files and image assets under the configured storage root (默认指向独立内容项目 `2601-synapse-content/social-media-data`)
- 独立项目 `2601-synapse-content` 读取数据并构建/部署静态站点

### Data Storage Split

Content and operational data (views/likes/comments) live in **two separate roots**:

| Data | Root | Layout |
|------|------|--------|
| Content Markdown + images | `apps/extension/2601-synapse-content/social-media-data` (`--storage-root`) | `<year>/<month>/<day>-<platform>-<title>.md` |
| Engagement metrics | `/Users/lei/studio/social/metrics` (`--metrics-root`) | `<platform>/<year>/<month>/<day>-<title>.md` |

Content files never carry `engagement_*` front matter; metrics files carry
`views/likes/comments/reposts/reads/collects` plus a `content_path` back-reference.
A metrics file is only written when the payload includes an `engagement` object.

## Chrome Extension Development

### Build and Test

```bash
# Compile TypeScript to JavaScript
cd chrome-extension
bun run build

# Watch mode for continuous compilation
bun run watch

# Run tests (requires build first)
bun run test
```

### Project Structure

```
chrome-extension/
├── manifest.json              # Manifest V3 configuration
├── dist/                      # Compiled JavaScript output
├── content/                   # Content scripts for different platforms
│   ├── x-collector.ts        # Extracts tweets from X.com
│   ├── bilibili-collector.ts # Extracts works + metrics from the Bilibili creator center
│   ├── qzone-collector.ts    # Extracts feeds from QZone
│   └── collector.test.ts     # Integration tests
├── background/
│   └── service-worker.ts     # Background service worker
├── popup/
│   └── popup.ts              # Extension popup UI logic
├── options/
│   └── options.ts            # Settings page
├── logs/
│   └── logs.ts               # Logs viewer page
└── lib/                      # Shared utilities
    ├── types.d.ts            # TypeScript type definitions
    ├── storage.ts            # Chrome storage API wrapper
    ├── logger.ts             # Logging utility
    └── local-server-client.ts # Local server API wrapper
```

### Testing Collectors

The collectors are tested using target HTML files in `chrome-extension/target-html/`. Tests:
1. Load compiled collector code into a simulated DOM environment (using happy-dom)
2. Run collector functions against test HTML
3. Generate or validate JSON output in `target-html/*.json`

To test after modifications:
```bash
bun run build && bun run test
```

### Key Collector Patterns

Each collector follows a standard pattern for communication:

**Unified PageInfo Interface**
- All collectors implement `GET_PAGE_INFO` message handler
- Returns standardized `PageInfo` object defined in `lib/types.d.ts` (global type):
  ```typescript
  interface PageInfo {
    isTargetPage: boolean;      // Whether current page matches configured target
    itemCount: number;           // Number of content items found
    currentUrl: string;          // Current page URL
    pageIdentifier?: string;     // Platform-specific ID (user ID, group ID, etc.)
    [key: string]: any;          // Additional platform-specific data
  }
  ```
- PageInfo is a global type like CollectedContent - no import needed in collectors
- No special cases needed in popup.ts - all collectors use `isTargetPage` flag

**Popup Communication Architecture**
- popup.ts sends `GET_PAGE_INFO` message to all frames in current tab
- Each collector responds with standardized PageInfo
- Popup shows "Collect Now" button if any collector reports `isTargetPage: true`
- This design eliminates the need to modify popup.ts when adding new platforms

Each collector exposes two main functions:
- `findAll*()` - Parses DOM and returns element references
- `collect*Data()` - Extracts data from individual elements

For example, X collector has:
- `findAllTweetsX()` - Returns tweet DOM elements
- `collectTweetDataX(element)` - Returns structured tweet data

### Adding a New Content Source

1. Create new TypeScript file in `content/` (e.g., `new-platform-collector.ts`)
2. Implement PageInfo return (no import needed - it's a global type):
   ```typescript
   // PageInfo is defined in lib/types.d.ts as a global type
   async function getPageInfo(): Promise<PageInfo> {
     return {
       isTargetPage: true/false,  // REQUIRED: matches target config
       itemCount: 0,               // REQUIRED: number of items found
       currentUrl: window.location.href,  // REQUIRED
       pageIdentifier: 'user123',  // OPTIONAL: platform-specific ID
       // Add any platform-specific data here
     };
   }
   ```
3. Implement the following:
   - `findAll*()` - Find content elements in DOM
   - `collect*Data()` - Extract data from elements
   - Message listener for `GET_PAGE_INFO`, `COLLECT_CURRENT`, and `POP_TO_CONTENT_COLLECT`
4. Add content script entry to `manifest.json`
5. Add platform config to `lib/platforms.ts`
6. Add UI elements to `options.html` and `options.ts`
7. Add storage types to `lib/types.d.ts`
8. Create test HTML file in `target-html/`
9. Add test case to `collector.test.ts`
10. Build and test with `npm run test`

**Important**: The popup will automatically detect the new collector through `GET_PAGE_INFO` messaging - no need to modify `popup.ts`!

## Website & Content Data

> 站点与数据已拆分到独立项目 **`apps/extension/2601-synapse-content`**，详见该项目根目录 `README.md`。本仓库不再包含 `website/` 与 `social-media-data/`。

- 数据目录：`apps/extension/2601-synapse-content/social-media-data`（由本仓库 server 通过 `--storage-root` 写入）
- 站点构建：`cd apps/extension/2601-synapse-content/website && bun run build`（`prebuild` 会自动执行 `bun run sync`）
- 部署：静态产物 `website/dist/`，用 `wrangler` 发布（见该项目 `wrangler.jsonc`）



 
 

## Local Server Development

The local server is a Go HTTP service under `server/`. It receives extension payloads and writes Markdown files plus local image assets.

```bash
cd server
go build -o synapse-server .
./synapse-server --token mysecret --storage-root /Users/lei/dev/projects/apps/extension/2601-synapse-content/social-media-data
```

Core endpoints:
- `POST /collect` saves one item
- `POST /check/batch` checks duplicate URLs
- `GET /stats` returns storage/cache counts

## Key Technologies

| Component | Stack |
|-----------|-------|
| Chrome Extension | Manifest V3, TypeScript, Vanilla DOM APIs |
| Local Server | Go, net/http, Markdown + YAML Front Matter |
| Website (独立项目 `2601-synapse-content`) | Astro 4, TypeScript, Material Design 3 |
| Runtime | Bun (website/scripts), Node.js (extension) |

## Development Tips

### Chrome Extension

- Use `console.log()` in content scripts and background worker—view logs via:
  - Content script: Inspect page (F12)
  - Service worker: Chrome DevTools → Extensions → click "service worker"
- The extension checks for duplicate content by URL hash to prevent re-collection
- The extension sends content to the local server configured in options (`localServerUrl`, `localServerToken`)
- Test HTML files in `target-html/` should be representative of actual page structure

### Website

站点与数据在独立项目 `apps/extension/2601-synapse-content`，本仓库不包含站点代码。相关说明见该项目 `README.md`。

### Common Tasks

**Running specific test in extension:**
```bash
# Only run X.com collector test
bun test content/collector.test.ts -t "X.com Collector"
```

**Debugging Notion data:** Print the raw response in `scripts/sync-data.ts` to inspect Notion's API response structure. The sync script is the only place Notion is called.

**Checking website build size:**
```bash
cd /Users/lei/dev/projects/apps/extension/2601-synapse-content/website && bun run build && du -sh dist/
```

## Debugging

**Extension not showing button**: Check manifest.json `host_permissions` includes the target domain. Reload extension after manifest changes.

**Local server save fails**: Verify the server is running, the extension Local Server URL matches the server address, and the bearer token matches `--token`.
