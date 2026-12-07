package main

import (
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// ImageData represents a single image payload sent by the extension.
type ImageData struct {
	Data        string `json:"data"`         // base64-encoded image bytes
	MimeType    string `json:"mime_type"`    // e.g. "image/jpeg"
	OriginalURL string `json:"original_url"` // source URL (for fallback reference)
}

// AuthorInfo mirrors the extension's AuthorInfo type.
type AuthorInfo struct {
	Username    string `json:"username"`
	DisplayName string `json:"displayName"`
}

// EngagementMetrics mirrors the extension's EngagementMetrics interface.
type EngagementMetrics struct {
	Likes          *int     `json:"likes,omitempty"`
	Comments       *int     `json:"comments,omitempty"`
	Reposts        *int     `json:"reposts,omitempty"`
	Reads          *int     `json:"reads,omitempty"`
	Views          *int     `json:"views,omitempty"`
	Collects       *int     `json:"collects,omitempty"`
	Danmaku        *int     `json:"danmaku,omitempty"`
	Coins          *int     `json:"coins,omitempty"`
	Fans           *int     `json:"fans,omitempty"`
	CoverClickRate *float64 `json:"coverClickRate,omitempty"`
	AvgPlayRatio   *float64 `json:"avgPlayRatio,omitempty"`
}

// CollectedContent mirrors the Chrome extension's CollectedContent interface.
// Images are base64-encoded instead of remote URLs.
//
// X posts also carry thread fields when the collector could see them.
// statusId is the durable identity (the /status/<id> snowflake). The URL is
// not: it embeds the screen name, which changes when an account is renamed.
type CollectedContent struct {
	Source            string             `json:"source"` // required
	Type              string             `json:"type"`   // text|image|video|article|unknown
	Title             string             `json:"title"`  // optional, used for readable filenames
	Text              string             `json:"text"`   // required
	Images            []ImageData        `json:"images"` // base64 images
	Videos            []string           `json:"videos"` // remote video URLs (stored as refs)
	Links             []string           `json:"links"`
	Tags              []string           `json:"tags"`
	Timestamp         string             `json:"timestamp"` // required, ISO 8601
	URL               string             `json:"url"`       // required
	Author            AuthorInfo         `json:"author"`
	CollectedAt       string             `json:"collectedAt"` // required
	Engagement        *EngagementMetrics `json:"engagement,omitempty"`
	StatusID          string             `json:"statusId,omitempty"`
	ConversationID    string             `json:"conversationId,omitempty"`
	InReplyToStatusID string             `json:"inReplyToStatusId,omitempty"`
	InReplyToUsername string             `json:"inReplyToUsername,omitempty"`
	ThreadPosition    *int               `json:"threadPosition,omitempty"`
}

// SaveResult is returned after a successful save.
type SaveResult struct {
	ID               string
	Path             string
	ImagesDownloaded int
}

// MetricsResult is returned after a successful metrics save.
type MetricsResult struct {
	Path string // relative to the metrics root: platform/year/month/day-title.md
}

// parseContentTime parses the ISO-8601 timestamp of a collected item,
// falling back to the current time when it is empty or malformed.
func parseContentTime(value string) time.Time {
	ts, err := time.Parse(time.RFC3339, value)
	if err != nil {
		// Try without timezone offset
		ts, err = time.Parse("2006-01-02T15:04:05Z", value)
		if err != nil {
			return time.Now()
		}
	}
	return ts
}

// SaveContent writes the content as a Markdown file with YAML front matter
// and saves any base64 images to the images/ sub-directory.
func SaveContent(cfg *Config, content CollectedContent, hashID string) (*SaveResult, error) {
	ts := parseContentTime(content.Timestamp)

	year := ts.Format("2006")
	month := ts.Format("01")
	day := ts.Format("02")
	shortID := hashID[:16]

	dirPath := filepath.Join(cfg.StorageRoot, year, month)
	imgDir := filepath.Join(dirPath, "images")

	if err := os.MkdirAll(imgDir, 0755); err != nil {
		return nil, fmt.Errorf("create directories: %w", err)
	}

	// Save base64 images to disk
	var localImagePaths []string
	var remoteImageFallbacks []string
	imagesDownloaded := 0

	for i, img := range content.Images {
		if img.Data == "" {
			if img.OriginalURL != "" {
				remoteImageFallbacks = append(remoteImageFallbacks, img.OriginalURL)
			}
			continue
		}

		ext := mimeToExt(img.MimeType)
		filename := fmt.Sprintf("%s_%d.%s", shortID, i, ext)
		imgPath := filepath.Join(imgDir, filename)

		decoded, decErr := base64.StdEncoding.DecodeString(img.Data)
		if decErr != nil {
			decoded, decErr = base64.RawStdEncoding.DecodeString(img.Data)
		}
		if decErr != nil {
			if img.OriginalURL != "" {
				remoteImageFallbacks = append(remoteImageFallbacks, img.OriginalURL)
			}
			continue
		}

		if writeErr := os.WriteFile(imgPath, decoded, 0644); writeErr != nil {
			if img.OriginalURL != "" {
				remoteImageFallbacks = append(remoteImageFallbacks, img.OriginalURL)
			}
			continue
		}

		localImagePaths = append(localImagePaths, fmt.Sprintf("images/%s", filename))
		imagesDownloaded++
	}

	// Build full markdown document
	mdContent := buildMarkdown(hashID, content, localImagePaths, remoteImageFallbacks)

	mdFilename := buildMarkdownFilename(day, content, shortID, dirPath)
	mdPath := filepath.Join(dirPath, mdFilename)
	if err := os.WriteFile(mdPath, []byte(mdContent), 0644); err != nil {
		return nil, fmt.Errorf("write markdown file: %w", err)
	}

	return &SaveResult{
		ID:               shortID,
		Path:             filepath.Join(year, month, mdFilename),
		ImagesDownloaded: imagesDownloaded,
	}, nil
}

// renderContentMarkdown computes the Markdown that UpdateContent would write for
// this payload, without touching the filesystem.
//
// Image paths are deterministic (hash id + index + extension), so the rendered
// text can be compared against the file on disk to decide whether a write is
// needed at all.
func renderContentMarkdown(cfg *Config, content CollectedContent, hashID, relPath string) string {
	var localImagePaths []string
	var remoteImageFallbacks []string

	for i, img := range content.Images {
		if img.Data == "" {
			if img.OriginalURL != "" {
				remoteImageFallbacks = append(remoteImageFallbacks, img.OriginalURL)
			}
			continue
		}

		ext := mimeToExt(img.MimeType)
		filename := fmt.Sprintf("%s_%d.%s", hashID[:16], i, ext)

		if _, decErr := base64.StdEncoding.DecodeString(img.Data); decErr != nil {
			if _, rawErr := base64.RawStdEncoding.DecodeString(img.Data); rawErr != nil {
				if img.OriginalURL != "" {
					remoteImageFallbacks = append(remoteImageFallbacks, img.OriginalURL)
				}
				continue
			}
		}

		localImagePaths = append(localImagePaths, fmt.Sprintf("images/%s", filename))
	}

	return buildMarkdown(hashID, content, localImagePaths, remoteImageFallbacks)
}

// UpdateContent fully overwrites an existing Markdown file at relPath (relative to storageRoot)
// with new content, preserving the same hash_id and file location.
func UpdateContent(cfg *Config, content CollectedContent, hashID string, relPath string) (*SaveResult, error) {
	absPath := filepath.Join(cfg.StorageRoot, relPath)
	imgDir := filepath.Join(filepath.Dir(absPath), "images")

	if err := os.MkdirAll(imgDir, 0755); err != nil {
		return nil, fmt.Errorf("create images directory: %w", err)
	}

	var localImagePaths []string
	var remoteImageFallbacks []string
	imagesDownloaded := 0

	for i, img := range content.Images {
		if img.Data == "" {
			if img.OriginalURL != "" {
				remoteImageFallbacks = append(remoteImageFallbacks, img.OriginalURL)
			}
			continue
		}

		ext := mimeToExt(img.MimeType)
		shortID := hashID[:16]
		filename := fmt.Sprintf("%s_%d.%s", shortID, i, ext)
		imgPath := filepath.Join(imgDir, filename)

		decoded, decErr := base64.StdEncoding.DecodeString(img.Data)
		if decErr != nil {
			decoded, decErr = base64.RawStdEncoding.DecodeString(img.Data)
		}
		if decErr != nil {
			if img.OriginalURL != "" {
				remoteImageFallbacks = append(remoteImageFallbacks, img.OriginalURL)
			}
			continue
		}

		if writeErr := os.WriteFile(imgPath, decoded, 0644); writeErr != nil {
			if img.OriginalURL != "" {
				remoteImageFallbacks = append(remoteImageFallbacks, img.OriginalURL)
			}
			continue
		}

		localImagePaths = append(localImagePaths, fmt.Sprintf("images/%s", filename))
		imagesDownloaded++
	}

	mdContent := buildMarkdown(hashID, content, localImagePaths, remoteImageFallbacks)

	if err := os.WriteFile(absPath, []byte(mdContent), 0644); err != nil {
		return nil, fmt.Errorf("overwrite markdown file: %w", err)
	}

	return &SaveResult{
		ID:               hashID[:16],
		Path:             relPath,
		ImagesDownloaded: imagesDownloaded,
	}, nil
}

// metricsHasValues reports whether the payload carries at least one metric.
func metricsHasValues(e *EngagementMetrics) bool {
	if e == nil {
		return false
	}
	return e.Views != nil || e.Likes != nil || e.Comments != nil ||
		e.Reposts != nil || e.Reads != nil || e.Collects != nil ||
		e.Danmaku != nil || e.Coins != nil || e.Fans != nil ||
		e.CoverClickRate != nil || e.AvgPlayRatio != nil
}

// SaveMetrics writes the engagement metrics of an item to a separate Markdown
// file under the metrics root, following
// <platform>/<year>/<month>/<day>-<title>.md.
// The content file itself stays free of operational data.
// It returns (nil, nil) when no metrics root is configured or the item carries
// no metrics at all.
func SaveMetrics(cfg *Config, content CollectedContent, hashID, contentRelPath string) (*MetricsResult, error) {
	if cfg.MetricsRoot == "" || !metricsHasValues(content.Engagement) {
		return nil, nil
	}

	ts := parseContentTime(content.Timestamp)
	platform := slugify(strings.ToLower(content.Source), 24)
	if platform == "" {
		platform = "unknown"
	}
	year := ts.Format("2006")
	month := ts.Format("01")
	day := ts.Format("02")

	dirPath := filepath.Join(cfg.MetricsRoot, platform, year, month)
	if err := os.MkdirAll(dirPath, 0755); err != nil {
		return nil, fmt.Errorf("create metrics directory: %w", err)
	}

	filename := buildMetricsFilename(content, hashID, dirPath, day)
	absPath := filepath.Join(dirPath, filename)
	md := buildMetricsMarkdown(hashID, content, contentRelPath, time.Now().Format(time.RFC3339))

	if err := os.WriteFile(absPath, []byte(md), 0644); err != nil {
		return nil, fmt.Errorf("write metrics file: %w", err)
	}

	return &MetricsResult{
		Path: filepath.ToSlash(filepath.Join(platform, year, month, filename)),
	}, nil
}

// buildMetricsFilename derives <day>-<title>.md for the metrics file, mirroring
// the day prefix used by content files. An existing file for the same item is
// reused (even after a title change), whereas a name collision with a different
// item gets a short id suffix.
func buildMetricsFilename(content CollectedContent, hashID string, dirPath, day string) string {
	shortID := hashID[:16]

	titleSource := strings.TrimSpace(content.Title)
	maxTitleRunes := 64
	if titleSource == "" {
		titleSource = firstRunes(strings.TrimSpace(content.Text), 8)
		maxTitleRunes = 8
	}

	title := slugify(titleSource, maxTitleRunes)
	if title == "" {
		title = shortID[:8]
	}
	if day = strings.TrimSpace(day); day == "" {
		day = "00"
	}

	filename := fmt.Sprintf("%s-%s.md", day, title)
	absPath := filepath.Join(dirPath, filename)

	candidateExists := false
	if _, err := os.Stat(absPath); err == nil {
		if extractHashIDFromFile(absPath) == hashID {
			return filename
		}
		candidateExists = true
	}

	// The item may already own a metrics file under its previous title
	if existing := findMetricsFileByHash(dirPath, hashID); existing != "" {
		return existing
	}

	if candidateExists {
		return fmt.Sprintf("%s-%s-%s.md", day, title, shortID[:8])
	}
	return filename
}

// findMetricsFileByHash returns the file name in dirPath whose front matter
// carries hashID, or "" when none matches.
func findMetricsFileByHash(dirPath, hashID string) string {
	entries, err := os.ReadDir(dirPath)
	if err != nil {
		return ""
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".md") {
			continue
		}
		if extractHashIDFromFile(filepath.Join(dirPath, entry.Name())) == hashID {
			return entry.Name()
		}
	}
	return ""
}

// buildMetricsMarkdown assembles the front matter of a metrics file.
func buildMetricsMarkdown(hashID string, c CollectedContent, contentRelPath, updatedAt string) string {
	var sb strings.Builder

	sb.WriteString("---\n")
	wf := func(key, val string) {
		if val != "" {
			fmt.Fprintf(&sb, "%s: %q\n", key, val)
		}
	}
	wf("id", hashID[:16])
	wf("hash_id", hashID)
	wf("source", c.Source)
	wf("title", c.Title)
	wf("url", c.URL)
	wf("author_username", c.Author.Username)
	wf("author_display_name", c.Author.DisplayName)
	wf("original_date", c.Timestamp)
	wf("collected_at", c.CollectedAt)
	wf("content_path", filepath.ToSlash(contentRelPath))
	wf("metrics_updated_at", updatedAt)

	e := c.Engagement
	wi := func(key string, val *int) {
		if val != nil {
			fmt.Fprintf(&sb, "%s: %d\n", key, *val)
		}
	}
	wi("views", e.Views)
	wi("likes", e.Likes)
	wi("comments", e.Comments)
	wi("reposts", e.Reposts)
	wi("reads", e.Reads)
	wi("collects", e.Collects)
	wi("danmaku", e.Danmaku)
	wi("coins", e.Coins)
	wi("fans", e.Fans)
	wf2 := func(key string, val *float64) {
		if val != nil {
			fmt.Fprintf(&sb, "%s: %s\n", key, strconv.FormatFloat(*val, 'f', -1, 64))
		}
	}
	wf2("cover_click_rate_pct", e.CoverClickRate)
	wf2("avg_play_ratio_pct", e.AvgPlayRatio)
	sb.WriteString("---\n")

	return sb.String()
}

// buildMarkdown assembles the YAML front matter and body of the Markdown file.
func buildMarkdown(hashID string, c CollectedContent, localImages, remoteImages []string) string {
	shortID := hashID[:16]
	var sb strings.Builder

	// --- Front matter ---
	sb.WriteString("---\n")
	wf := func(key, val string) {
		if val != "" {
			fmt.Fprintf(&sb, "%s: %q\n", key, val)
		}
	}
	wf("id", shortID)
	wf("hash_id", hashID)
	wf("source", c.Source)
	wf("type", c.Type)
	wf("title", c.Title)
	wf("url", c.URL)
	wf("original_date", c.Timestamp)
	wf("collected_at", c.CollectedAt)
	wf("author_username", c.Author.Username)
	wf("author_display_name", c.Author.DisplayName)
	wf("status_id", c.StatusID)
	wf("conversation_id", c.ConversationID)
	wf("in_reply_to_status_id", c.InReplyToStatusID)
	wf("in_reply_to_username", c.InReplyToUsername)
	if c.ThreadPosition != nil && *c.ThreadPosition >= 0 {
		fmt.Fprintf(&sb, "thread_position: %d\n", *c.ThreadPosition)
	}

	if len(c.Tags) > 0 {
		sb.WriteString("tags:\n")
		for _, t := range c.Tags {
			fmt.Fprintf(&sb, "  - %q\n", t)
		}
	}
	if len(localImages) > 0 {
		sb.WriteString("images:\n")
		for _, img := range localImages {
			fmt.Fprintf(&sb, "  - %q\n", img)
		}
	}
	if len(remoteImages) > 0 {
		sb.WriteString("images_remote_fallback:\n")
		for _, img := range remoteImages {
			fmt.Fprintf(&sb, "  - %q\n", img)
		}
	}
	if len(c.Videos) > 0 {
		sb.WriteString("videos:\n")
		for _, v := range c.Videos {
			fmt.Fprintf(&sb, "  - %q\n", v)
		}
	}
	if len(c.Links) > 0 {
		sb.WriteString("links:\n")
		for _, l := range c.Links {
			fmt.Fprintf(&sb, "  - %q\n", l)
		}
	}
	sb.WriteString("status: \"collected\"\n")
	sb.WriteString("server_version: \"2\"\n")
	sb.WriteString("---\n\n")

	// --- Body ---
	if c.Text != "" {
		sb.WriteString(c.Text)
		sb.WriteString("\n")
	}

	// Inline image references for Markdown viewers
	for _, img := range localImages {
		fmt.Fprintf(&sb, "\n![image](%s)\n", img)
	}

	return sb.String()
}

func buildMarkdownFilename(day string, content CollectedContent, shortID, dirPath string) string {
	platform := slugify(strings.ToLower(content.Source), 24)
	if platform == "" {
		platform = "unknown"
	}

	titleSource := strings.TrimSpace(content.Title)
	maxTitleRunes := 64
	if titleSource == "" {
		titleSource = firstRunes(strings.TrimSpace(content.Text), 8)
		maxTitleRunes = 8
	}

	title := slugify(titleSource, maxTitleRunes)
	if title == "" {
		title = shortID[:8]
	}

	base := fmt.Sprintf("%s-%s-%s", day, platform, title)
	filename := base + ".md"
	if _, err := os.Stat(filepath.Join(dirPath, filename)); os.IsNotExist(err) {
		return filename
	}

	return fmt.Sprintf("%s-%s.md", base, shortID[:8])
}

func slugify(value string, maxRunes int) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}

	var sb strings.Builder
	lastWasDash := false
	written := 0

	for _, r := range value {
		if maxRunes > 0 && written >= maxRunes {
			break
		}
		if unicode.IsControl(r) {
			continue
		}

		if isFilenameSeparator(r) {
			if sb.Len() > 0 && !lastWasDash {
				sb.WriteRune('-')
				lastWasDash = true
			}
			continue
		}

		sb.WriteRune(r)
		lastWasDash = false
		written++
	}

	return strings.Trim(sb.String(), "-.")
}

func isFilenameSeparator(r rune) bool {
	if unicode.IsSpace(r) {
		return true
	}
	switch r {
	case '/', '\\', ':', '*', '?', '"', '<', '>', '|', '#', '%', '&', '{', '}', '$', '!', '\'', '@', '+', '`', '=', '，', '。', '、', '；', '：', '？', '！':
		return true
	default:
		return false
	}
}

func firstRunes(value string, maxRunes int) string {
	var sb strings.Builder
	count := 0
	for _, r := range value {
		if count >= maxRunes {
			break
		}
		sb.WriteRune(r)
		count++
	}
	return sb.String()
}

func mimeToExt(mime string) string {
	switch strings.ToLower(mime) {
	case "image/jpeg", "image/jpg":
		return "jpg"
	case "image/png":
		return "png"
	case "image/gif":
		return "gif"
	case "image/webp":
		return "webp"
	default:
		return "jpg"
	}
}
