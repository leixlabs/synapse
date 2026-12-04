package main

import (
	"bufio"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

var (
	statusPathRe = regexp.MustCompile(`(?i)/(?:status|statuses)/(\d+)`)
	digitsRe     = regexp.MustCompile(`^\d+$`)
	// Filename suffix added when two different items share a readable name.
	hashSuffixRe = regexp.MustCompile(`-[0-9a-f]{8}\.md$`)
)

// xIdentity is the durable dedupe key for an X post: "x-status:<snowflake>".
// Screen names are not part of it. A rename (leigoto → leixlabs) keeps the
// same status id and must hit the same file.
func xIdentity(c CollectedContent) (string, bool) {
	if !isXSource(c.Source) {
		return "", false
	}
	id := statusIDForContent(c)
	if id == "" {
		return "", false
	}
	return "x-status:" + id, true
}

func isXSource(source string) bool {
	return strings.EqualFold(strings.TrimSpace(source), "X")
}

func statusIDForContent(c CollectedContent) string {
	if id := cleanStatusID(c.StatusID); id != "" {
		return id
	}
	if isXSource(c.Source) {
		if u, err := url.Parse(strings.TrimSpace(c.URL)); err == nil {
			if id := statusIDFromPath(u.Path); id != "" {
				return id
			}
		}
	}
	return xStatusID(c.URL)
}

// xStatusID extracts a tweet id from an x.com / twitter.com permalink.
// Query strings, /photo/N, and /analytics suffixes are ignored.
func xStatusID(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return ""
	}
	if !isXHost(u.Hostname()) {
		return ""
	}
	return statusIDFromPath(u.Path)
}

func statusIDFromPath(path string) string {
	m := statusPathRe.FindStringSubmatch(path)
	if m == nil {
		return ""
	}
	return m[1]
}

func cleanStatusID(v string) string {
	v = strings.Trim(strings.TrimSpace(v), `"'`)
	if digitsRe.MatchString(v) {
		return v
	}
	return ""
}

func isXHost(host string) bool {
	host = strings.ToLower(strings.TrimSpace(host))
	host = strings.TrimPrefix(host, "www.")
	host = strings.TrimPrefix(host, "mobile.")
	switch host {
	case "x.com", "twitter.com", "vxtwitter.com", "fxtwitter.com", "fixupx.com":
		return true
	default:
		return false
	}
}

// canonicalXURL rewrites a permalink to https://x.com/<handle>/status/<id>
// with no query string. The handle comes from the author when present, then
// from the URL. Identity does not depend on this string.
func canonicalXURL(rawURL, username string) string {
	id := xStatusID(rawURL)
	if id == "" {
		if u, err := url.Parse(strings.TrimSpace(rawURL)); err == nil {
			id = statusIDFromPath(u.Path)
		}
	}
	if id == "" {
		return strings.TrimSpace(rawURL)
	}
	handle := cleanHandle(username)
	if handle == "" {
		handle = xHandleFromURL(rawURL)
	}
	if handle == "" {
		return "https://x.com/i/status/" + id
	}
	return "https://x.com/" + handle + "/status/" + id
}

func xHandleFromURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return ""
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	for i, part := range parts {
		if !strings.EqualFold(part, "status") && !strings.EqualFold(part, "statuses") {
			continue
		}
		if i == 0 {
			return ""
		}
		handle := parts[i-1]
		if strings.EqualFold(handle, "i") || strings.EqualFold(handle, "web") || strings.EqualFold(handle, "intent") {
			return ""
		}
		return cleanHandle(handle)
	}
	return ""
}

func cleanHandle(v string) string {
	v = strings.TrimSpace(v)
	v = strings.TrimPrefix(v, "@")
	if v == "" || strings.ContainsAny(v, "\r\n\"\\/ ") {
		return ""
	}
	if len(v) > 15 {
		return ""
	}
	return v
}

// normalizeXContent canonicalizes an X payload in place and drops thread
// fields that are not safe to write into YAML. Non-X items are left alone.
func normalizeXContent(c *CollectedContent) {
	if c == nil || !isXSource(c.Source) {
		return
	}
	c.StatusID = statusIDForContent(*c)
	c.ConversationID = cleanStatusID(c.ConversationID)
	c.InReplyToStatusID = cleanStatusID(c.InReplyToStatusID)
	c.InReplyToUsername = cleanHandle(c.InReplyToUsername)
	if c.ThreadPosition != nil {
		pos := *c.ThreadPosition
		if pos < 0 || pos > 10000 {
			c.ThreadPosition = nil
		}
	}
	if c.StatusID != "" {
		if canon := canonicalXURL(c.URL, c.Author.Username); canon != "" {
			c.URL = canon
		}
	}
	c.Author.Username = cleanHandle(c.Author.Username)
}

// preserveThreadFields keeps thread metadata already stored on disk when a
// later upsert is less specific. A profile recrawl that only sees the root
// permalink must not wipe a conversation id captured from the thread page.
func preserveThreadFields(storageRoot, relPath string, content *CollectedContent) {
	if content == nil || !isXSource(content.Source) || relPath == "" {
		return
	}
	scalars, err := readFrontScalars(filepath.Join(storageRoot, filepath.FromSlash(relPath)))
	if err != nil || scalars == nil {
		return
	}
	storedConv := cleanStatusID(scalars["conversation_id"])
	storedParent := cleanStatusID(scalars["in_reply_to_status_id"])
	storedUser := cleanHandle(scalars["in_reply_to_username"])
	storedPos, hasPos := parseNonNegInt(scalars["thread_position"])

	if content.ConversationID == "" {
		content.ConversationID = storedConv
	} else if storedConv != "" && content.StatusID != "" && storedConv != content.StatusID && content.ConversationID == content.StatusID {
		content.ConversationID = storedConv
	}
	if content.InReplyToStatusID == "" {
		content.InReplyToStatusID = storedParent
	}
	if content.InReplyToUsername == "" {
		content.InReplyToUsername = storedUser
	}
	if !hasPos {
		return
	}
	if content.ThreadPosition == nil {
		content.ThreadPosition = &storedPos
		return
	}
	if storedPos > 0 && *content.ThreadPosition == 0 && storedConv != "" && storedConv != content.StatusID {
		content.ThreadPosition = &storedPos
	}
}

func parseNonNegInt(v string) (int, bool) {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0, false
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 || n > 10000 {
		return 0, false
	}
	return n, true
}

// readFrontScalars reads YAML scalar keys from a Markdown front matter.
// List values are skipped. The returned map is nil when the file has no
// front matter.
func readFrontScalars(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	// Titles and URLs are short; the default 64K token is enough for front matter.
	lineNum := 0
	inFront := false
	out := map[string]string{}

	for scanner.Scan() {
		line := scanner.Text()
		lineNum++
		if lineNum == 1 {
			if strings.TrimSpace(line) != "---" {
				return nil, nil
			}
			inFront = true
			continue
		}
		if !inFront {
			break
		}
		if strings.TrimSpace(line) == "---" {
			break
		}
		if strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") || strings.HasPrefix(line, "-") {
			continue
		}
		key, val, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		val = strings.TrimSpace(val)
		if key == "" || val == "" {
			continue
		}
		out[key] = unquoteYAML(val)
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// setFrontMatterScalars replaces or inserts scalar front-matter keys.
// Existing list blocks are preserved. updates with an empty value are ignored.
func setFrontMatterScalars(raw string, updates map[string]string) (string, error) {
	newline := "\n"
	if strings.Contains(raw, "\r\n") {
		newline = "\r\n"
		raw = strings.ReplaceAll(raw, "\r\n", "\n")
	}
	lines := strings.Split(raw, "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != "---" {
		return "", fmt.Errorf("missing front matter")
	}
	end := -1
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "---" {
			end = i
			break
		}
	}
	if end < 0 {
		return "", fmt.Errorf("unterminated front matter")
	}

	seen := map[string]bool{}
	for i := 1; i < end; i++ {
		line := lines[i]
		if strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") || strings.HasPrefix(line, "-") {
			continue
		}
		key, _, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		val, exists := updates[key]
		if !exists || val == "" {
			continue
		}
		lines[i] = fmt.Sprintf("%s: %q", key, val)
		seen[key] = true
	}

	order := []string{
		"status_id",
		"conversation_id",
		"in_reply_to_status_id",
		"in_reply_to_username",
		"url",
		"author_username",
		"author_display_name",
	}
	var insert []string
	for _, key := range order {
		val, ok := updates[key]
		if !ok || seen[key] || val == "" {
			continue
		}
		insert = append(insert, fmt.Sprintf("%s: %q", key, val))
	}
	if len(insert) > 0 {
		merged := make([]string, 0, len(lines)+len(insert))
		merged = append(merged, lines[:end]...)
		merged = append(merged, insert...)
		merged = append(merged, lines[end:]...)
		lines = merged
	}
	out := strings.Join(lines, "\n")
	if newline == "\r\n" {
		out = strings.ReplaceAll(out, "\n", "\r\n")
	}
	return out, nil
}
